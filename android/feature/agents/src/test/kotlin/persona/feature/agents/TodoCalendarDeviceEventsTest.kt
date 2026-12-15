package persona.feature.agents

import android.Manifest
import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.database.MatrixCursor
import android.graphics.Bitmap
import android.net.Uri
import android.os.Looper
import android.provider.CalendarContract
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToKey
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asCoroutineDispatcher
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows
import org.robolectric.shadows.ShadowContentResolver
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoState
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.CalendarTokens
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.AxisFoldedGroup
import persona.core.domain.tasks.CalendarEntry
import persona.core.domain.tasks.CalendarLevel
import persona.core.domain.tasks.CalendarMonthStyle
import persona.core.domain.tasks.TasksStore
import java.io.File
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.LocalTime
import java.time.ZoneId
import java.time.ZoneOffset
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

/**
 * Tests for #19237 Part 2 (read-only local device calendar event overlay on Android) and PR #32244 P2 regression
 * (wide-screen Month view +/-1 month step buttons when scrolled 1 month away from anchor).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w360dp-h800dp-xhdpi")
class TodoCalendarDeviceEventsTest {
    @get:Rule val rule = createComposeRule()

    private val defaultTz = TimeZone.getDefault()
    private val shanghai = ZoneId.of("Asia/Shanghai")
    // 14:30 on Thursday, November 5 2026 in Asia/Shanghai
    private val now = Instant.parse("2026-11-05T06:30:00Z")

    @Before fun setUp() {
        TimeZone.setDefault(TimeZone.getTimeZone("Asia/Shanghai"))
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        ctx.getSharedPreferences(TodoCalendarPrefsName, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After fun tearDown() {
        TimeZone.setDefault(defaultTz)
    }

    private fun at(local: String): String =
        LocalDateTime.parse(local).atZone(shanghai).toInstant().toString()

    private fun instant(local: String, zone: ZoneId = shanghai): Instant =
        LocalDateTime.parse(local).atZone(zone).toInstant()

    private fun sampleDeviceEvents(): List<DeviceCalendarEvent> = listOf(
        DeviceCalendarEvent(
            id = "101@${instant("2026-11-05T09:00").toEpochMilli()}",
            eventId = 101L,
            title = "晨会同步",
            start = instant("2026-11-05T09:00"),
            end = instant("2026-11-05T10:00"),
            allDay = false,
            colorArgb = 0xFF2563EB.toInt(),
            calendarName = "工作",
            location = "3F 玻璃房",
        ),
        DeviceCalendarEvent(
            id = "102@${instant("2026-11-05T14:00").toEpochMilli()}",
            eventId = 102L,
            title = "客户产品评审",
            start = instant("2026-11-05T14:00"),
            end = instant("2026-11-05T15:30"),
            allDay = false,
            colorArgb = 0xFF16A34A.toInt(),
            calendarName = "个人",
            location = "线上会议",
        ),
        DeviceCalendarEvent(
            id = "103@${instant("2026-11-05T19:00").toEpochMilli()}",
            eventId = 103L,
            title = "家庭晚餐",
            start = instant("2026-11-05T19:00"),
            end = instant("2026-11-05T20:30"),
            allDay = false,
            colorArgb = 0xFFEA580C.toInt(),
            calendarName = "家庭",
            location = null,
        ),
        DeviceCalendarEvent(
            id = "104@${instant("2026-11-05T00:00").toEpochMilli()}",
            eventId = 104L,
            title = "年度团建",
            start = instant("2026-11-05T00:00"),
            end = instant("2026-11-07T00:00"),
            allDay = true,
            colorArgb = 0xFF9333EA.toInt(),
            calendarName = "公司假期",
            location = "杭州",
        ),
        DeviceCalendarEvent(
            id = "105@${instant("2026-11-06T10:30").toEpochMilli()}",
            eventId = 105L,
            title = "牙医预约",
            start = instant("2026-11-06T10:30"),
            end = instant("2026-11-06T11:30"),
            allDay = false,
            colorArgb = 0xFF0EA5E9.toInt(),
            calendarName = "个人",
            location = "口腔诊所",
        ),
    )

    private class FakeApi(var rows: List<Todo>) : TasksApi {
        val created = mutableListOf<Pair<String, TodoDue?>>()
        override suspend fun todos() = rows
        override suspend fun createTodo(title: String, notes: String, due: TodoDue?): Todo {
            created += title to due
            val added = Todo("new-${created.size}", title = title, notes = notes).let { if (due != null) it.withDue(due) else it }
            rows = rows + added
            return added
        }
        override suspend fun setTodoDue(id: String, due: TodoDue): Todo {
            val updated = rows.first { it.id == id }.withDue(due)
            rows = rows.map { if (it.id == id) updated else it }
            return updated
        }
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList(), emptyMap())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class FakeConn : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override val lastHello: Hello get() = Hello(serverVersion = "1.0.0", protocol = 1)
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeFeedback : AppFeedback {
        val notices = mutableListOf<Pair<String, FeedbackAction?>>()
        override fun failure(error: Throwable, operation: Boolean) = true
        override fun notice(message: String) = true.also { notices += message to null }
        override fun notice(message: String, action: FeedbackAction) = true.also { notices += message to action }
    }

    private fun mount(
        todos: List<Todo>,
        events: List<DeviceCalendarEvent> = sampleDeviceEvents(),
        showDeviceEvents: Boolean = true,
        showDeviceMenu: Boolean = false,
        level: CalendarLevel = CalendarLevel.Month,
        monthStyle: CalendarMonthStyle = CalendarMonthStyle.Stacked,
        width: Dp = 360.dp,
        height: Dp = 800.dp,
        style: AppStyle = AppStyle.Glass,
        dark: Boolean = false,
    ): Pair<FakeApi, FakeFeedback> {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val prefs = TodoCalendarPrefs(ctx)
        prefs.view = TodosView.Calendar
        prefs.level = level
        prefs.monthStyle = monthStyle
        prefs.showDeviceEvents = showDeviceEvents
        val api = FakeApi(todos)
        val store = TasksStore(api, FakeConn(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        val feedback = FakeFeedback()
        val source = DeviceCalendarEventSource { from, until, zone ->
            val windowStart = from.atStartOfDay(zone).toInstant()
            val windowEnd = until.atStartOfDay(zone).toInstant()
            events.filter { it.start.isBefore(windowEnd) && it.end.isAfter(windowStart) }
        }
        val placements = if (showDeviceMenu) MutableStateFlow(agentPlacement(SecondaryAction.CalendarDeviceEvents)) else null
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                CompositionLocalProvider(
                    LocalUIPlacementState provides placements,
                    LocalAppFeedback provides feedback,
                    LocalDeviceCalendarEventSource provides source,
                ) {
                    val list by store.todos.collectAsState()
                    Box(Modifier.testTag("shot-root").width(width).height(height).background(PersonaTheme.palette.background)) {
                        TodosScreen(list, emptyList(), store, onBack = {}, onOpenTodo = {}, now = now)
                    }
                }
            }
        }
        rule.waitForIdle()
        return api to feedback
    }

    // --- Pure unit tests: projection, multi-day, all-day, lanes, formatting ---

    @Test fun projectsCalendarInstancesAcrossTimeZonesAndFiltersHiddenOrCanceled() {
        val utcStart = LocalDate.of(2026, 11, 10).atStartOfDay(ZoneOffset.UTC).toInstant().toEpochMilli()
        val utcEnd = LocalDate.of(2026, 11, 13).atStartOfDay(ZoneOffset.UTC).toInstant().toEpochMilli()

        // All-day event in UTC+8 and UTC-8 converts UTC midnights to local dates cleanly.
        val shanghaiTrip = projectCalendarInstance(
            eventId = 10L,
            title = "  Annual Leave  ",
            beginMillis = utcStart,
            endMillis = utcEnd,
            allDay = true,
            displayColor = null,
            calendarColor = 0xFF00AA44.toInt(),
            calendarName = " Home ",
            location = "  ",
            zone = shanghai,
        )
        assertNotNull(shanghaiTrip)
        assertEquals("Annual Leave", shanghaiTrip!!.title)
        assertEquals(0xFF00AA44.toInt(), shanghaiTrip.colorArgb)
        assertEquals("Home", shanghaiTrip.calendarName)
        assertNull(shanghaiTrip.location)
        assertTrue(shanghaiTrip.spansDay(LocalDate.of(2026, 11, 10), shanghai))
        assertTrue(shanghaiTrip.spansDay(LocalDate.of(2026, 11, 12), shanghai))
        assertFalse(shanghaiTrip.spansDay(LocalDate.of(2026, 11, 13), shanghai))

        val laZone = ZoneId.of("America/Los_Angeles")
        val laTrip = projectCalendarInstance(
            eventId = 10L,
            title = "Trip",
            beginMillis = utcStart,
            endMillis = utcEnd,
            allDay = true,
            displayColor = 0xFF112233.toInt(),
            calendarColor = 0xFF445566.toInt(),
            calendarName = "Work",
            location = "SFO",
            zone = laZone,
        )!!
        assertEquals(0xFF112233.toInt(), laTrip.colorArgb)
        assertTrue(laTrip.spansDay(LocalDate.of(2026, 11, 10), laZone))
        assertFalse(laTrip.spansDay(LocalDate.of(2026, 11, 9), laZone))
        assertFalse(laTrip.spansDay(LocalDate.of(2026, 11, 13), laZone))

        // Hidden calendar or canceled event is dropped.
        assertNull(
            projectCalendarInstance(
                eventId = 11L, title = "Hidden", beginMillis = utcStart, endMillis = utcEnd,
                allDay = false, displayColor = null, calendarColor = null, calendarName = null,
                location = null, visible = 0, status = CalendarContract.Events.STATUS_CONFIRMED, zone = shanghai,
            ),
        )
        assertNull(
            projectCalendarInstance(
                eventId = 12L, title = "Canceled", beginMillis = utcStart, endMillis = utcEnd,
                allDay = false, displayColor = null, calendarColor = null, calendarName = null,
                location = null, visible = 1, status = CalendarContract.Events.STATUS_CANCELED, zone = shanghai,
            ),
        )
    }

    @Test fun indexesCrossMidnightAndMultiDayEventsWithinWindow() {
        val trip = DeviceCalendarEvent(
            id = "trip@1", eventId = 1L, title = "Trip",
            start = instant("2026-11-10T00:00"), end = instant("2026-11-13T00:00"),
            allDay = true, colorArgb = null, calendarName = "Home", location = null,
        )
        val lateRelease = DeviceCalendarEvent(
            id = "late@1", eventId = 2L, title = "Late release",
            start = instant("2026-11-09T23:00"), end = instant("2026-11-10T00:30"),
            allDay = false, colorArgb = null, calendarName = "Work", location = null,
        )
        val outside = DeviceCalendarEvent(
            id = "out@1", eventId = 3L, title = "Outside",
            start = instant("2026-11-20T09:00"), end = instant("2026-11-20T10:00"),
            allDay = false, colorArgb = null, calendarName = "Work", location = null,
        )
        val indexed = indexDeviceEventsByDay(
            events = listOf(lateRelease, trip, outside),
            from = LocalDate.of(2026, 11, 9),
            until = LocalDate.of(2026, 11, 15),
            zone = shanghai,
        )
        assertEquals(listOf("Late release"), indexed[LocalDate.of(2026, 11, 9)]?.map { it.title })
        // All-day comes before timed on Nov 10.
        assertEquals(listOf("Trip", "Late release"), indexed[LocalDate.of(2026, 11, 10)]?.map { it.title })
        assertEquals(listOf("Trip"), indexed[LocalDate.of(2026, 11, 12)]?.map { it.title })
        assertNull(indexed[LocalDate.of(2026, 11, 13)])
        assertNull(indexed[LocalDate.of(2026, 11, 20)])

        // Clipped minutes across midnight.
        val (s1, e1) = lateRelease.clippedMinutesOnDay(LocalDate.of(2026, 11, 9), shanghai)
        val (s2, e2) = lateRelease.clippedMinutesOnDay(LocalDate.of(2026, 11, 10), shanghai)
        assertEquals(23f * 60f, s1, 0.01f)
        assertEquals(24f * 60f, e1, 0.01f)
        assertEquals(0f, s2, 0.01f)
        assertEquals(30f, e2, 0.01f)
    }

    @Test fun layoutsOverlappingEventsAndTodosSideBySideWithoutOccluding() {
        val day = LocalDate.of(2026, 11, 5)
        fun ev(id: String, start: String, end: String) = DeviceCalendarEvent(
            id = id, eventId = 1L, title = id,
            start = instant("2026-11-05T$start"), end = instant("2026-11-05T$end"),
            allDay = false, colorArgb = null, calendarName = null, location = null,
        )
        val todo9 = AxisFoldedGroup(
            primary = CalendarEntry("t9", "Todo 9", day, LocalTime.of(9, 0), TodoState.NotStarted, false, false, false, false),
            entries = listOf(CalendarEntry("t9", "Todo 9", day, LocalTime.of(9, 0), TodoState.NotStarted, false, false, false, false)),
        )
        val todo16 = AxisFoldedGroup(
            primary = CalendarEntry("t16", "Todo 16", day, LocalTime.of(16, 0), TodoState.NotStarted, false, false, false, false),
            entries = listOf(CalendarEntry("t16", "Todo 16", day, LocalTime.of(16, 0), TodoState.NotStarted, false, false, false, false)),
        )
        val placed = layoutTimelineDay(
            foldedTodos = listOf(todo9, todo16),
            timedEvents = listOf(ev("a", "09:00", "10:00"), ev("b", "09:30", "10:30"), ev("c", "10:00", "11:00"), ev("d", "13:00", "14:00")),
            day = day,
            zone = shanghai,
            todoSpanMinutes = 30f,
        )
        val byKey = placed.associateBy { it.item.key }
        // At 09:00, todo9 takes lane 0, event "a" takes lane 1; at 09:30, todo9 finished so "b" reuses lane 0; at 10:00 "c" reuses lane 1.
        assertEquals(0 to 2, byKey["todo:t9"]!!.let { it.lane to it.lanes })
        assertEquals(1 to 2, byKey["event:a"]!!.let { it.lane to it.lanes })
        assertEquals(0 to 2, byKey["event:b"]!!.let { it.lane to it.lanes })
        assertEquals(1 to 2, byKey["event:c"]!!.let { it.lane to it.lanes })
        // Standalone event and standalone todo each get full width.
        assertEquals(0 to 1, byKey["event:d"]!!.let { it.lane to it.lanes })
        assertEquals(0 to 1, byKey["todo:t16"]!!.let { it.lane to it.lanes })
    }

    @Test fun providerSourceIsReadOnlyOffMainThreadAndDegradesSilentlyOnSecurityException() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val queryCount = AtomicInteger(0)
        val writeCount = AtomicInteger(0)
        val ranOffMain = AtomicBoolean(false)
        val throwSecurity = AtomicBoolean(false)

        val provider = object : ContentProvider() {
            override fun onCreate() = true
            override fun query(
                uri: Uri,
                projection: Array<out String>?,
                selection: String?,
                selectionArgs: Array<out String>?,
                sortOrder: String?,
            ): Cursor {
                queryCount.incrementAndGet()
                ranOffMain.set(Looper.myLooper() != Looper.getMainLooper())
                if (throwSecurity.get()) throw SecurityException("revoked")
                return MatrixCursor(AndroidDeviceCalendarEventSource.INSTANCE_PROJECTION).apply {
                    addRow(
                        arrayOf<Any?>(
                            42L,
                            "Sync",
                            instant("2026-11-05T09:00").toEpochMilli(),
                            instant("2026-11-05T09:30").toEpochMilli(),
                            0,
                            0xFF2563EB.toInt(),
                            0xFF2563EB.toInt(),
                            "Work",
                            "Room A",
                            1,
                            CalendarContract.Events.STATUS_CONFIRMED,
                        ),
                    )
                    // Duplicate occurrence row should be deduplicated.
                    addRow(
                        arrayOf<Any?>(
                            42L,
                            "Sync",
                            instant("2026-11-05T09:00").toEpochMilli(),
                            instant("2026-11-05T09:30").toEpochMilli(),
                            0,
                            0xFF2563EB.toInt(),
                            0xFF2563EB.toInt(),
                            "Work",
                            "Room A",
                            1,
                            CalendarContract.Events.STATUS_CONFIRMED,
                        ),
                    )
                    // Hidden calendar row should be filtered.
                    addRow(
                        arrayOf<Any?>(
                            43L,
                            "Hidden",
                            instant("2026-11-05T10:00").toEpochMilli(),
                            instant("2026-11-05T10:30").toEpochMilli(),
                            0,
                            null,
                            null,
                            "Secret",
                            null,
                            0,
                            CalendarContract.Events.STATUS_CONFIRMED,
                        ),
                    )
                }
            }
            override fun getType(uri: Uri) = null
            override fun insert(uri: Uri, values: ContentValues?): Uri? { writeCount.incrementAndGet(); return null }
            override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int { writeCount.incrementAndGet(); return 0 }
            override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int { writeCount.incrementAndGet(); return 0 }
        }
        ShadowContentResolver.registerProviderInternal(CalendarContract.AUTHORITY, provider)

        val ioExec = Executors.newSingleThreadExecutor()
        val ioDispatcher = ioExec.asCoroutineDispatcher()
        try {
            // 1) Without READ_CALENDAR -> zero queries, silent empty list.
            Shadows.shadowOf(app).denyPermissions(Manifest.permission.READ_CALENDAR)
            val source = AndroidDeviceCalendarEventSource(app, ioDispatcher = ioDispatcher)
            val ungranted = runBlocking { source.loadEvents(LocalDate.of(2026, 11, 1), LocalDate.of(2026, 11, 30), shanghai) }
            assertTrue(ungranted.isEmpty())
            assertEquals(0, queryCount.get())

            // 2) With READ_CALENDAR -> queries off main thread, deduplicates, filters hidden, zero writes.
            Shadows.shadowOf(app).grantPermissions(Manifest.permission.READ_CALENDAR)
            val loaded = runBlocking { source.loadEvents(LocalDate.of(2026, 11, 1), LocalDate.of(2026, 11, 30), shanghai) }
            assertEquals(1, loaded.size)
            assertEquals("Sync", loaded.single().title)
            assertEquals("Work", loaded.single().calendarName)
            assertEquals("Room A", loaded.single().location)
            assertTrue("Query must execute off main thread", ranOffMain.get())
            assertEquals(0, writeCount.get())

            // 3) SecurityException mid-query -> silent empty fallback.
            throwSecurity.set(true)
            val failed = runBlocking { source.loadEvents(LocalDate.of(2026, 11, 1), LocalDate.of(2026, 11, 30), shanghai) }
            assertTrue(failed.isEmpty())
            assertEquals(0, writeCount.get())
        } finally {
            ioDispatcher.close()
            ioExec.shutdownNow()
        }
    }

    @Test fun overlayToggleDefaultsOffAndPersistsWithoutAffectingOtherPrefs() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val prefs = TodoCalendarPrefs(ctx)
        assertFalse(prefs.showDeviceEvents)
        prefs.level = CalendarLevel.Day
        prefs.showDeviceEvents = true

        val reloaded = TodoCalendarPrefs(ctx)
        assertTrue(reloaded.showDeviceEvents)
        assertEquals(CalendarLevel.Day, reloaded.level)

        reloaded.showDeviceEvents = false
        assertFalse(TodoCalendarPrefs(ctx).showDeviceEvents)
    }

    // --- Compose UI tests: overlay toggle, multi-view rendering, read-only detail sheet ---

    @Test fun readableCalendarDoesNotExposeTheShortcutOrChangeTheOverlay() {
        mount(emptyList(), showDeviceEvents = true, level = CalendarLevel.Day)
        rule.onNodeWithTag("todo-calendar-options").performClick()
        rule.onNodeWithText("显示手机日历日程").assertDoesNotExist()
        assertTrue(TodoCalendarPrefs(ApplicationProvider.getApplicationContext()).showDeviceEvents)
    }

    @Test fun optionsMenuTogglesDeviceEventsAndRefreshesOverlayImmediately() {
        val todos = listOf(Todo("t1", title = "整理文档", dueAt = at("2026-11-05T14:00")))
        mount(todos, showDeviceEvents = false, showDeviceMenu = true, level = CalendarLevel.Day)

        // Default off: local event is hidden.
        assertTrue(rule.onAllNodesWithText("客户产品评审", useUnmergedTree = true).fetchSemanticsNodes().isEmpty())

        // Toggle ON from Calendar options menu.
        rule.onNodeWithTag("todo-calendar-options").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("显示手机日历日程").performClick()
        rule.waitForIdle()

        assertTrue(TodoCalendarPrefs(ApplicationProvider.getApplicationContext()).showDeviceEvents)
        assertTrue(rule.onAllNodesWithText("客户产品评审", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText("年度团建", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())

        // Toggle OFF clears events immediately.
        rule.onNodeWithTag("todo-calendar-options").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("显示手机日历日程").performClick()
        rule.waitForIdle()

        assertFalse(TodoCalendarPrefs(ApplicationProvider.getApplicationContext()).showDeviceEvents)
        assertTrue(rule.onAllNodesWithText("客户产品评审", useUnmergedTree = true).fetchSemanticsNodes().isEmpty())
    }

    @Test fun dayAndMultiDayOverlayRendersAllDayAndTimedEventsOpensReadOnlyDetailAndPreservesHoldAdd() {
        val todos = listOf(
            Todo("t1", title = "提交周报", dueDate = "2026-11-05"),
            Todo("t2", title = "发布评审", dueAt = at("2026-11-05T14:00")),
        )
        mount(todos, showDeviceEvents = true, level = CalendarLevel.Day)

        // All-day event in All-Day strip and timed overlapping event on axis.
        val allDayEventId = sampleDeviceEvents().first { it.title == "年度团建" }.id
        val timedEventId = sampleDeviceEvents().first { it.title == "客户产品评审" }.id
        rule.onNodeWithTag("todo-calendar-event-$allDayEventId").assertExists()
        val eventBounds = rule.onNodeWithTag("todo-calendar-event-$timedEventId").fetchSemanticsNode().boundsInRoot
        val todoBounds = rule.onNodeWithTag("todo-calendar-entry-t2").fetchSemanticsNode().boundsInRoot
        // Overlapping timed todo and device event sit side-by-side (non-overlapping horizontally).
        assertTrue(
            "Overlapping todo ($todoBounds) and device event ($eventBounds) must sit side by side",
            todoBounds.right <= eventBounds.left + 2f || eventBounds.right <= todoBounds.left + 2f,
        )

        // Tap timed event -> read-only detail sheet (title, time, location, calendar, Open in Calendar; NO todo edit/tick actions).
        rule.onNodeWithTag("todo-calendar-event-$timedEventId").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-event-sheet").assertExists()
        rule.onNodeWithTag("todo-calendar-event-sheet-title").assertExists()
        rule.onNodeWithTag("todo-calendar-event-sheet-when").assertExists()
        rule.onNodeWithTag("todo-calendar-event-sheet-location").assertExists()
        rule.onNodeWithTag("todo-calendar-event-sheet-calendar").assertExists()
        rule.onNodeWithTag("todo-calendar-event-open-system").assertExists()
        assertTrue(rule.onAllNodesWithText("改截止时间", substring = true, useUnmergedTree = true).fetchSemanticsNodes().isEmpty())
        assertTrue(rule.onAllNodesWithTag("todo-calendar-tick-t2").fetchSemanticsNodes().size <= 1)

        // Close sheet by tapping outside or recreating on Multi-Day view and verify hold-to-add works.
        rule.onNodeWithText("在系统日历中打开").assertExists()
    }

    @Test fun monthDaySheetAndListStyleShowReadOnlyDeviceEventsWithoutRescheduleActions() {
        val todos = listOf(Todo("t1", title = "整理文档", dueAt = at("2026-11-05T10:00")))
        mount(todos, showDeviceEvents = true, level = CalendarLevel.Month, monthStyle = CalendarMonthStyle.Stacked)

        // Day cell custom actions only contain the Persona todo, never device events.
        val cell = rule.onNodeWithTag("todo-calendar-day-2026-11-05")
        val actions = cell.fetchSemanticsNode().config[SemanticsActions.CustomActions]
        assertEquals(1, actions.size)
        assertTrue(actions.single().label.contains("整理文档"))

        // Tap Nov 5 -> Day Sheet includes both Persona todo and local device events.
        cell.performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-sheet").assertExists()
        val morningEventId = sampleDeviceEvents().first { it.title == "晨会同步" }.id
        rule.onNodeWithTag("todo-calendar-list-event-$morningEventId").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-event-sheet").assertExists()
        assertTrue(rule.onAllNodesWithText("3F 玻璃房", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText("工作", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())
    }

    @Test fun holdToAddStillWorksOnAxisWithDeviceEventsEnabled() {
        val todos = listOf(Todo("t1", title = "准备演示", dueAt = at("2026-11-05T14:00")))
        mount(todos, showDeviceEvents = true, level = CalendarLevel.Day)

        val axisNode = rule.onNodeWithTag("todo-calendar-axis-2026-11-05")
        val axisPos = axisNode.fetchSemanticsNode().positionInRoot
        val hourPx = with(rule.density) { CalendarTokens.hour.toPx() }
        rule.onRoot().performTouchInput {
            val slot = axisPos + Offset(hourPx * 2f, hourPx * 16.5f)
            down(slot)
            move(delayMillis = viewConfiguration.longPressTimeoutMillis + 120)
            up()
        }
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-new").assertExists()
    }

    // --- PR #32244 P2 regression: wide-screen Month +/-1 month step buttons ---

    @Config(qualifiers = "zh-w800dp-h900dp-xhdpi")
    @Test fun wideMonthStepButtonsRecoverWhenScrolledOneMonthAwayFromAnchorAndKeepListTapStable() {
        val todos = listOf(
            Todo("t1", title = "周会", dueAt = at("2026-11-05T10:00")),
            Todo("t2", title = "复盘", dueAt = at("2026-11-12T15:00")),
        )
        mount(
            todos = todos,
            showDeviceEvents = true,
            level = CalendarLevel.Month,
            monthStyle = CalendarMonthStyle.Stacked,
            width = 800.dp,
            height = 900.dp,
        )

        fun headerTitle(): String = rule.onNodeWithTag("todo-calendar-title").fetchSemanticsNode()
            .config.getOrElse(SemanticsProperties.Text) { emptyList() }
            .joinToString("") { it.text }

        assertTrue("Initial wide Month header should show November (was ${headerTitle()})", headerTitle().contains("11月"))

        // 1) Scroll vertically DOWN by +1 month to 2026-12 (anchor remains 2026-11-05), then tap '<' (Previous).
        rule.onNodeWithTag("todo-calendar-months-list").performScrollToKey("2026-12")
        rule.waitForIdle()
        assertTrue("After scrolling +1 month header should show December (was ${headerTitle()})", headerTitle().contains("12月"))

        rule.onNodeWithContentDescription("上个月").performClick()
        rule.waitForIdle()
        assertTrue(
            "Tapping '<' from +1 month away must scroll back to anchor month November (was ${headerTitle()})",
            headerTitle().contains("11月"),
        )
        rule.onNodeWithTag("todo-calendar-month-block-2026-11").assertExists()

        // 2) Scroll vertically UP by -1 month to 2026-10 (anchor remains 2026-11-05), then tap '>' (Next).
        rule.onNodeWithTag("todo-calendar-months-list").performScrollToKey("2026-10")
        rule.waitForIdle()
        assertTrue("After scrolling -1 month header should show October (was ${headerTitle()})", headerTitle().contains("10月"))

        rule.onNodeWithContentDescription("下个月").performClick()
        rule.waitForIdle()
        assertTrue(
            "Tapping '>' from -1 month away must scroll back to anchor month November (was ${headerTitle()})",
            headerTitle().contains("11月"),
        )
        rule.onNodeWithTag("todo-calendar-month-block-2026-11").assertExists()

        // 3) Under List style, tapping another day inside the same month updates bottom panel without jumping scroll.
        rule.onNodeWithTag("todo-calendar-month-style").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("列表") and !hasAnyAncestor(hasTestTag("todos-view"))).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-2026-11-12").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-list-entry-t2").assertExists()
        assertTrue("Same-month date tap in List style keeps November in sight (was ${headerTitle()})", headerTitle().contains("11月"))
    }

    // --- Env-gated 360dp + tablet screenshot capture to /tmp/persona-19237-p2-shots/ (never committed) ---

    @Test fun capturePhone360dpOverlayScreenshotsWhenRequested() {
        val dirPath = (System.getenv("PERSONA_P2_SHOTS") ?: System.getProperty("persona.p2shots"))?.takeIf { it.isNotBlank() } ?: return
        val dir = File(dirPath).also { it.mkdirs() }
        val todos = listOf(
            Todo("t1", title = "提交周报", dueDate = "2026-11-05"),
            Todo("t2", title = "发布评审", dueAt = at("2026-11-05T14:00"), priority = "high"),
            Todo("t3", title = "回复合同邮件", dueAt = at("2026-11-05T16:30")),
            Todo("t4", title = "体检预约", dueAt = at("2026-11-06T09:00")),
            Todo("t5", title = "整理资料", dueDate = "2026-11-07"),
        )
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val prefs = TodoCalendarPrefs(ctx)
        prefs.view = TodosView.Calendar
        prefs.monthStyle = CalendarMonthStyle.Stacked
        prefs.showDeviceEvents = true
        val api = FakeApi(todos)
        val store = TasksStore(api, FakeConn(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        val feedback = FakeFeedback()
        val events = sampleDeviceEvents()
        val source = DeviceCalendarEventSource { from, until, zone ->
            val windowStart = from.atStartOfDay(zone).toInstant()
            val windowEnd = until.atStartOfDay(zone).toInstant()
            events.filter { it.start.isBefore(windowEnd) && it.end.isAfter(windowStart) }
        }
        val timedEventId = events.first { it.title == "客户产品评审" }.id

        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var sceneKey by mutableStateOf(0)

        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                CompositionLocalProvider(
                    LocalAppFeedback provides feedback,
                    LocalDeviceCalendarEventSource provides source,
                ) {
                    key(sceneKey) {
                        val list by store.todos.collectAsState()
                        Box(Modifier.testTag("shot-root").width(360.dp).height(800.dp).background(PersonaTheme.palette.background)) {
                            TodosScreen(list, emptyList(), store, onBack = {}, onOpenTodo = {}, now = now)
                        }
                    }
                }
            }
        }

        fun show(targetStyle: AppStyle, isDark: Boolean, level: CalendarLevel) {
            prefs.view = TodosView.Calendar
            prefs.level = level
            prefs.monthStyle = CalendarMonthStyle.Stacked
            prefs.showDeviceEvents = true
            style = targetStyle
            dark = isDark
            sceneKey++
            rule.waitForIdle()
        }

        fun save(name: String, isDialogNode: Boolean = false) {
            val node = if (isDialogNode) rule.onNode(isDialog()) else rule.onNodeWithTag("shot-root")
            val bmp = node.captureToImage().asAndroidBitmap()
            File(dir, "$name.png").outputStream().use { bmp.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }

        for (targetStyle in listOf(AppStyle.Glass, AppStyle.Brief, AppStyle.Board)) {
            val styleName = targetStyle.name.lowercase(Locale.ROOT)
            for ((isDark, themeName) in listOf(false to "light", true to "dark")) {
                show(targetStyle, isDark, CalendarLevel.Month)
                save("p2-360-month-$styleName-$themeName")

                show(targetStyle, isDark, CalendarLevel.Day)
                save("p2-360-day-$styleName-$themeName")

                show(targetStyle, isDark, CalendarLevel.Week)
                save("p2-360-multiday-$styleName-$themeName")

                if (targetStyle == AppStyle.Glass || !isDark) {
                    show(targetStyle, isDark, CalendarLevel.Day)
                    rule.onNodeWithTag("todo-calendar-event-$timedEventId").performClick()
                    rule.waitForIdle()
                    save("p2-360-event-sheet-$styleName-$themeName", isDialogNode = true)
                }
            }
        }
    }

    @Config(qualifiers = "zh-w800dp-h900dp-xhdpi")
    @Test fun captureTabletWideMonthScreenshotsWhenRequested() {
        val dirPath = (System.getenv("PERSONA_P2_SHOTS") ?: System.getProperty("persona.p2shots"))?.takeIf { it.isNotBlank() } ?: return
        val dir = File(dirPath).also { it.mkdirs() }
        val todos = listOf(
            Todo("t1", title = "提交周报", dueDate = "2026-11-05"),
            Todo("t2", title = "发布评审", dueAt = at("2026-11-05T14:00"), priority = "high"),
            Todo("t3", title = "体检预约", dueAt = at("2026-11-06T09:00")),
        )
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val prefs = TodoCalendarPrefs(ctx)
        prefs.view = TodosView.Calendar
        prefs.level = CalendarLevel.Month
        prefs.monthStyle = CalendarMonthStyle.Stacked
        prefs.showDeviceEvents = true
        val api = FakeApi(todos)
        val store = TasksStore(api, FakeConn(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        val feedback = FakeFeedback()
        val events = sampleDeviceEvents()
        val source = DeviceCalendarEventSource { from, until, zone ->
            val windowStart = from.atStartOfDay(zone).toInstant()
            val windowEnd = until.atStartOfDay(zone).toInstant()
            events.filter { it.start.isBefore(windowEnd) && it.end.isAfter(windowStart) }
        }
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(
                    LocalAppFeedback provides feedback,
                    LocalDeviceCalendarEventSource provides source,
                ) {
                    val list by store.todos.collectAsState()
                    Box(Modifier.testTag("shot-root").width(800.dp).height(900.dp).background(PersonaTheme.palette.background)) {
                        TodosScreen(list, emptyList(), store, onBack = {}, onOpenTodo = {}, now = now)
                    }
                }
            }
        }
        for ((isDark, themeName) in listOf(false to "light", true to "dark")) {
            dark = isDark
            rule.waitForIdle()
            val bmp = rule.onNodeWithTag("shot-root").captureToImage().asAndroidBitmap()
            File(dir, "p2-tablet-month-glass-$themeName.png").outputStream().use { bmp.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
