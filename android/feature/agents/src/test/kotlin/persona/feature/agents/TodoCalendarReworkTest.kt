package persona.feature.agents

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeLeft
import androidx.compose.ui.test.swipeRight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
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
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoDue
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.CalendarLevel
import persona.core.domain.tasks.CalendarMonthStyle
import persona.core.domain.tasks.TasksStore
import java.io.File
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.ZoneId
import java.util.Locale
import java.util.TimeZone

/**
 * Comprehensive verification for the Android calendar rework (#19237, Part 1):
 * - Simplified Chinese lunar calculation via android.icu.util.ChineseCalendar (zh-Hans only)
 * - Per-device preference persistence (level, dayLevel, monthStyle, hourHeightDp)
 * - Phone hierarchy navigation (Year <-> Month <-> Single Day / Multi-Day) and Tablet segmented 4-level control
 * - Month Stacked / Compact / List styles + interactive tick with Undo
 * - System edge-back gesture safety across ALL 4 levels (Year, Month, Single Day, Multi-Day) on both edges
 * - Timeline overlap folding ("and N more"), 2-column All Day row folding ("N more"), tick + Undo
 * - 23:59 bottom room visibility and clickability without overscroll
 * - Env-gated 360dp visual screenshot capture to /tmp/persona-19237-shots/ (never committed to git)
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-w360dp-h800dp-xhdpi")
class TodoCalendarReworkTest {
    @get:Rule val rule = createComposeRule()

    private val defaultTz = TimeZone.getDefault()
    private val shanghai = ZoneId.of("Asia/Shanghai")
    // 17:30 on Thursday, November 5 2026 in Asia/Shanghai
    private val now = Instant.parse("2026-11-05T09:30:00Z")

    @Before fun setUp() {
        TimeZone.setDefault(TimeZone.getTimeZone("Asia/Shanghai"))
        val ctx = ApplicationProvider.getApplicationContext<android.content.Context>()
        ctx.getSharedPreferences("todos_calendar", android.content.Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After fun tearDown() {
        TimeZone.setDefault(defaultTz)
    }

    private fun at(local: String) = LocalDateTime.parse(local).atZone(shanghai).toInstant().toString()

    private class FakeApi(var rows: List<Todo>) : TasksApi {
        val doneCalls = mutableListOf<Pair<String, Boolean>>()
        val moveCalls = mutableListOf<Pair<String, TodoDue>>()
        override suspend fun todos() = rows
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo {
            if (done != null) doneCalls += id to done
            val current = rows.first { it.id == id }
            val updated = current.copy(
                title = title ?: current.title,
                notes = notes ?: current.notes,
                doneAt = when (done) {
                    true -> "2026-11-05T09:31:00Z"
                    false -> null
                    null -> current.doneAt
                },
            )
            rows = rows.map { if (it.id == id) updated else it }
            return updated
        }
        override suspend fun setTodoDue(id: String, due: TodoDue): Todo {
            moveCalls += id to due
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

    private val feedback = FakeFeedback()
    private val opened = mutableListOf<String>()

    private fun mount(
        todos: List<Todo>,
        level: CalendarLevel = CalendarLevel.Month,
        monthStyle: CalendarMonthStyle = CalendarMonthStyle.Stacked,
        width: Dp = 360.dp,
        height: Dp = 800.dp,
        style: AppStyle = AppStyle.Glass,
        dark: Boolean = false,
        sessions: List<Session> = emptyList(),
    ): FakeApi {
        val prefs = TodoCalendarPrefs(ApplicationProvider.getApplicationContext())
        prefs.view = TodosView.Calendar
        prefs.level = level
        prefs.monthStyle = monthStyle
        val api = FakeApi(todos)
        val store = TasksStore(api, FakeConn(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    val list by store.todos.collectAsState()
                    Box(Modifier.testTag("shot-root").width(width).height(height).background(PersonaTheme.palette.background)) {
                        TodosScreen(list, sessions, store, onBack = {}, onOpenTodo = { opened += it }, now = now)
                    }
                }
            }
        }
        rule.waitForIdle()
        return api
    }

    @Test fun lunarLabelsWorkInSimplifiedChineseOnlyAndShowMonthNameOnFirstDay() {
        val zhHans = Locale.forLanguageTag("zh-Hans-CN")
        // 2026-02-17 is Chinese New Year (丙午年正月初一)
        assertEquals("正月", TodoCalendarLunar.dayLabel(LocalDate.of(2026, 2, 17), zhHans, shanghai))
        assertEquals("初二", TodoCalendarLunar.dayLabel(LocalDate.of(2026, 2, 18), zhHans, shanghai))
        assertEquals("丙午年", TodoCalendarLunar.yearLabel(2026, zhHans, shanghai))
        assertEquals("丙午年正月初一", TodoCalendarLunar.fullDateLabel(LocalDate.of(2026, 2, 17), zhHans, shanghai))
        // Non-null for zh without country (Robolectric "zh")
        assertNotNull(TodoCalendarLunar.dayLabel(LocalDate.of(2026, 11, 5), Locale.forLanguageTag("zh"), shanghai))

        // Strictly hidden outside Simplified Chinese
        for (other in listOf(Locale.US, Locale.JAPAN, Locale.forLanguageTag("zh-TW"), Locale.forLanguageTag("zh-Hant"))) {
            assertNull("dayLabel must be null for $other", TodoCalendarLunar.dayLabel(LocalDate.of(2026, 2, 17), other, shanghai))
            assertNull("fullDateLabel must be null for $other", TodoCalendarLunar.fullDateLabel(LocalDate.of(2026, 2, 17), other, shanghai))
            assertNull("yearLabel must be null for $other", TodoCalendarLunar.yearLabel(2026, other, shanghai))
        }
        // Cache key includes zone so lookups in distinct time zones stay independent
        val la = ZoneId.of("America/Los_Angeles")
        assertNotNull(TodoCalendarLunar.dayLabel(LocalDate.of(2026, 2, 17), zhHans, la))
        assertEquals("正月", TodoCalendarLunar.dayLabel(LocalDate.of(2026, 2, 17), zhHans, shanghai))
    }

    @Test fun preferencesPersistLevelMonthStyleAndClampedHourHeight() {
        val prefs = TodoCalendarPrefs(ApplicationProvider.getApplicationContext())
        assertEquals(CalendarLevel.Month, prefs.level)
        assertEquals(CalendarMonthStyle.Stacked, prefs.monthStyle)
        assertEquals(52f, prefs.hourHeightDp, 0.01f)

        prefs.level = CalendarLevel.Year
        prefs.dayLevel = CalendarLevel.Week
        prefs.monthStyle = CalendarMonthStyle.List
        prefs.hourHeightDp = 120f

        val reloaded = TodoCalendarPrefs(ApplicationProvider.getApplicationContext())
        assertEquals(CalendarLevel.Year, reloaded.level)
        assertEquals(CalendarLevel.Week, reloaded.dayLevel)
        assertEquals(CalendarMonthStyle.List, reloaded.monthStyle)
        assertEquals(120f, reloaded.hourHeightDp, 0.01f)

        // Clamping to 40..150 dp/h
        reloaded.hourHeightDp = 12f
        assertEquals(40f, reloaded.hourHeightDp, 0.01f)
        reloaded.hourHeightDp = 400f
        assertEquals(150f, reloaded.hourHeightDp, 0.01f)
    }

    @Test fun phoneHierarchyNavigatesYearMonthSingleDayAndMultiDay() {
        val todos = listOf(
            Todo("t1", title = "项目评审", dueAt = at("2026-11-05T14:00")),
            Todo("t2", title = "提交报告", dueDate = "2026-11-06"),
        )
        mount(todos, level = CalendarLevel.Month, width = 360.dp)
        // Phone uses Back header "‹ 2026" instead of segmented Day|Week|Month
        rule.onNodeWithTag("todo-calendar-mode").assertDoesNotExist()
        rule.onNodeWithTag("todo-calendar-up").assertExists()
        // Lunar labels visible in zh locale
        assertTrue(rule.onAllNodesWithTag("todo-calendar-lunar-2026-11-05", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())

        // Up to Year
        rule.onNodeWithTag("todo-calendar-up").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-year").assertExists()
        rule.onNodeWithTag("todo-calendar-year-lunar-2026", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("todo-calendar-up").assertDoesNotExist()

        // Tap November in Year -> Month
        rule.onNodeWithTag("todo-calendar-year-month-2026-11").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-months").assertExists()

        // Tap day 5 -> day sheet -> Show Day -> Single Day
        rule.onNodeWithTag("todo-calendar-day-2026-11-05").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-show-day").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-level").assertExists()
        rule.onNodeWithTag("todo-calendar-up").assertExists()

        // Switch Single Day -> Multi-Day (2 columns: Nov 5 & Nov 6)
        rule.onNodeWithTag("todo-calendar-day-level").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("多日").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-05").assertExists()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-06").assertExists()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-07").assertDoesNotExist()
    }

    @Config(qualifiers = "zh-w800dp-h900dp-xhdpi")
    @Test fun tabletKeepsSegmentedFourLevelControl() {
        mount(
            listOf(Todo("t1", title = "周会", dueAt = at("2026-11-05T10:00"))),
            level = CalendarLevel.Month,
            monthStyle = CalendarMonthStyle.List,
            width = 800.dp,
            height = 900.dp,
        )
        rule.onNodeWithTag("todo-calendar-mode").assertExists()
        // Stepping Month forward under List style scrolls to the next month and updates header title
        rule.onNodeWithContentDescription("下个月").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-month-block-2026-12").assertExists()
        val monthTitle = rule.onNodeWithTag("todo-calendar-title").fetchSemanticsNode()
            .config.getOrElse(SemanticsProperties.Text) { emptyList() }.joinToString("") { it.text }
        assertTrue("Tablet Month header should show December after stepping forward (was $monthTitle)", monthTitle.contains("12月"))

        // Switch to Year and step forward to next year
        rule.onNode(hasText("年") and hasAnyAncestor(hasTestTag("todo-calendar-mode"))).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-year").assertExists()
        rule.onNodeWithContentDescription("下一年").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-year-2027").assertExists()

        // Switch to Week: tablet Week shows all 7 days (Mon..Sun)
        rule.onNode(hasText("周") and hasAnyAncestor(hasTestTag("todo-calendar-mode"))).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-today").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-02").assertExists()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-08").assertExists()
    }

    @Test fun monthStylesSwitchAndListStyleTicksWithUndo() {
        val todos = listOf(
            Todo("t1", title = "整理文档", dueAt = at("2026-11-05T10:00")),
            Todo("t2", title = "联系客户", dueDate = "2026-11-06"),
        )
        val api = mount(todos, level = CalendarLevel.Month, monthStyle = CalendarMonthStyle.Stacked)

        // Switch Stacked -> Compact
        rule.onNodeWithTag("todo-calendar-month-style").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("紧凑").performClick()
        rule.waitForIdle()
        assertEquals(CalendarMonthStyle.Compact, TodoCalendarPrefs(ApplicationProvider.getApplicationContext()).monthStyle)

        // Switch Compact -> List
        rule.onNodeWithTag("todo-calendar-month-style").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("列表") and !hasAnyAncestor(hasTestTag("todos-view"))).performClick()
        rule.waitForIdle()
        assertEquals(CalendarMonthStyle.List, TodoCalendarPrefs(ApplicationProvider.getApplicationContext()).monthStyle)
        rule.onNodeWithTag("todo-calendar-list-panel").assertExists()
        rule.onNodeWithTag("todo-calendar-list-entry-t1").assertExists()

        // Tap Nov 6 updates the bottom list to show t2
        rule.onNodeWithTag("todo-calendar-day-2026-11-06").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-list-entry-t2").assertExists()

        // Ticking marks done and emits Undo notice; invoking Undo reopens it
        rule.onNodeWithTag("todo-calendar-tick-t2").performClick()
        rule.waitForIdle()
        assertEquals(listOf("t2" to true), api.doneCalls)
        val (_, undo) = feedback.notices.last()
        assertNotNull(undo)
        undo!!.run()
        rule.waitForIdle()
        assertEquals("t2" to false, api.doneCalls.last())
    }

    @Test fun systemBackEdgeSwipesNeverInterceptAcrossAllFourLevels() {
        val todos = listOf(Todo("t1", title = "任务A", dueAt = at("2026-11-05T10:00")))
        mount(todos, level = CalendarLevel.Day, width = 360.dp)

        fun titleText(): String =
            rule.onNodeWithTag("todo-calendar-title").fetchSemanticsNode().config.getOrElse(SemanticsProperties.Text) { emptyList() }
                .joinToString(" ") { it.text }

        // 1. Single Day: left-edge swipe right & right-edge swipe left from screen edges MUST NOT turn day
        val dayBefore = titleText()
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeRight(startX = edge, endX = centerX + 80f)
        }
        rule.waitForIdle()
        assertEquals("Left edge swipe must not turn Single Day", dayBefore, titleText())
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeLeft(startX = width - edge, endX = centerX - 80f)
        }
        rule.waitForIdle()
        assertEquals("Right edge swipe must not turn Single Day", dayBefore, titleText())

        // Interior swipe DOES turn Single Day
        rule.onNodeWithTag("shot-root").performTouchInput {
            swipeLeft(startX = centerX + 90f, endX = centerX - 90f)
        }
        rule.waitForIdle()
        assertFalse("Interior swipe must advance Single Day", titleText() == dayBefore)

        // 2. Multi-Day: left & right edge swipes from screen edges MUST NOT turn Multi-Day
        rule.onNodeWithTag("todo-calendar-day-level").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("多日").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-06").assertExists()
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeRight(startX = edge, endX = centerX + 80f)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-06").assertExists()
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeLeft(startX = width - edge, endX = centerX - 80f)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-day-header-2026-11-06").assertExists()

        // 3. Month: left & right edge swipes stay on Month without shifting anchor
        rule.onNodeWithTag("todo-calendar-up").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeRight(startX = edge, endX = centerX + 80f)
            swipeLeft(startX = width - edge, endX = centerX - 80f)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-months").assertExists()

        // 4. Year: left & right edge swipes stay on Year
        rule.onNodeWithTag("todo-calendar-up").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("shot-root").performTouchInput {
            val edge = with(rule.density) { 10.dp.toPx() }
            swipeRight(startX = edge, endX = centerX + 80f)
            swipeLeft(startX = width - edge, endX = centerX - 80f)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-year").assertExists()
    }

    @Test fun timelineOverlapFoldingAllDayFoldingTickUndoAnd2359Visibility() {
        val todos = listOf(
            Todo("ad1", title = "全天任务一", dueDate = "2026-11-05"),
            Todo("ad2", title = "全天任务二", dueDate = "2026-11-05"),
            Todo("ad3", title = "全天任务三", dueDate = "2026-11-05"),
            Todo("ad4", title = "全天任务四", dueDate = "2026-11-05"),
            Todo("ad5", title = "全天任务五", dueDate = "2026-11-05"),
            // Three overlapping entries around 14:00
            Todo("ov1", title = "重叠任务A", dueAt = at("2026-11-05T14:00")),
            Todo("ov2", title = "重叠任务B", dueAt = at("2026-11-05T14:10")),
            Todo("ov3", title = "重叠任务C", dueAt = at("2026-11-05T14:20")),
            // Late entry due at 23:59
            Todo("late", title = "午夜截止任务", dueAt = at("2026-11-05T23:59")),
        )
        val api = mount(todos, level = CalendarLevel.Day, width = 360.dp)

        // All Day folds 5 entries into 3 + "还有 2 项", tapping expands all 5 and shows "收起"
        rule.onNodeWithTag("todo-calendar-allday-more-2026-11-05").assertExists()
        rule.onNodeWithTag("todo-calendar-allday-more-2026-11-05").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-entry-ad5").assertExists()
        rule.onNodeWithTag("todo-calendar-allday-less-2026-11-05").assertExists()

        // Overlapping timed entries fold into "还有 2 项"; tapping expands overlap sheet listing all 3
        rule.onNodeWithTag("todo-calendar-overlap-more-ov1").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-overlap-sheet").assertExists()
        rule.onNodeWithTag("todo-calendar-list-entry-ov2").assertExists()
        rule.onNodeWithTag("todo-calendar-list-entry-ov3").assertExists()
        // Tick inside overlap sheet immediately updates live ToggleableState (not frozen snapshot) and Undo restores Off
        rule.onNodeWithTag("todo-calendar-tick-ov2").assertIsOff()
        rule.onNodeWithTag("todo-calendar-tick-ov2").performClick()
        rule.waitForIdle()
        assertEquals(listOf("ov2" to true), api.doneCalls)
        rule.onNodeWithTag("todo-calendar-tick-ov2").assertIsOn()
        feedback.notices.last().second!!.run()
        rule.waitForIdle()
        assertEquals("ov2" to false, api.doneCalls.last())
        rule.onNodeWithTag("todo-calendar-tick-ov2").assertIsOff()
        // Dismiss overlap sheet by opening ov3
        rule.onNodeWithTag("todo-calendar-list-entry-ov3").performClick()
        rule.waitForIdle()
        assertEquals(listOf("ov3"), opened)

        // 23:59 entry scrolls completely into viewport bounds without overscroll and is clickable
        val lateNode = rule.onNodeWithTag("todo-calendar-entry-late")
        lateNode.performScrollTo()
        rule.waitForIdle()
        val rootBounds = rule.onNodeWithTag("shot-root").fetchSemanticsNode().boundsInRoot
        val lateBounds = lateNode.fetchSemanticsNode().boundsInRoot
        assertTrue(
            "23:59 entry bottom (${lateBounds.bottom}) must be fully within viewport (${rootBounds.bottom})",
            lateBounds.bottom <= rootBounds.bottom,
        )
        lateNode.performClick()
        rule.waitForIdle()
        assertTrue("23:59 entry must be clickable", "late" in opened)
    }

    @Test fun capture360dpVisualReviewShotsWhenEnvSet() {
        val dirPath = System.getenv("PERSONA_19237_SHOTS_DIR") ?: return
        val dir = File(dirPath).also { it.mkdirs() }
        val sessions = listOf(
            Session("mac", "s1", title = "评审方案", state = "needs_you", updatedAt = "2026-11-05T09:00:00Z"),
            Session("mac", "s2", title = "构建流水线", state = "working", updatedAt = "2026-11-05T09:20:00Z"),
        )
        val sampleTodos = listOf(
            Todo("t1", title = "交周报", dueDate = "2026-11-03", doneAt = at("2026-11-03T17:00")),
            Todo("t2", title = "续域名", dueDate = "2026-11-04", priority = "high"),
            Todo("t3", title = "修复登录态", dueAt = at("2026-11-05T10:00"), agents = listOf(TodoAgent("mac", "s2"))),
            Todo("t4", title = "回复合同邮件", dueDate = "2026-11-05", agents = listOf(TodoAgent("mac", "s1"))),
            Todo("t5", title = "同步发布计划", dueDate = "2026-11-05"),
            Todo("t6", title = "准备周会", dueDate = "2026-11-05"),
            Todo("t7", title = "核对预算", dueDate = "2026-11-05"),
            Todo("t8", title = "归档纪要", dueDate = "2026-11-05"),
            Todo("t9", title = "产品评审", dueAt = at("2026-11-05T14:00"), priority = "high"),
            Todo("t10", title = "设计走查", dueAt = at("2026-11-05T14:10")),
            Todo("t11", title = "接口对齐", dueAt = at("2026-11-05T14:20")),
            Todo("t12", title = "体检预约", dueAt = at("2026-11-06T09:00"), remindAt = at("2026-11-06T08:00")),
            Todo("t13", title = "午夜截止任务", dueAt = at("2026-11-05T23:59")),
            Todo("t14", title = "无截止日期事项"),
        )

        fun saveShot(name: String) {
            val bmp = rule.onNodeWithTag("shot-root").captureToImage().asAndroidBitmap()
            File(dir, "$name.png").outputStream().use { bmp.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }

        // Only runs when explicitly requested via PERSONA_19237_SHOTS_DIR
        val cases = listOf(
            Triple("year-glass-light", CalendarLevel.Year, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, false)),
            Triple("year-glass-dark", CalendarLevel.Year, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, true)),
            Triple("month-stacked-glass-light", CalendarLevel.Month, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, false)),
            Triple("month-stacked-glass-dark", CalendarLevel.Month, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, true)),
            Triple("month-compact-glass-light", CalendarLevel.Month, Triple(CalendarMonthStyle.Compact, AppStyle.Glass, false)),
            Triple("month-list-glass-light", CalendarLevel.Month, Triple(CalendarMonthStyle.List, AppStyle.Glass, false)),
            Triple("month-list-glass-dark", CalendarLevel.Month, Triple(CalendarMonthStyle.List, AppStyle.Glass, true)),
            Triple("day-glass-light", CalendarLevel.Day, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, false)),
            Triple("day-glass-dark", CalendarLevel.Day, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, true)),
            Triple("multiday-glass-light", CalendarLevel.Week, Triple(CalendarMonthStyle.Stacked, AppStyle.Glass, false)),
            Triple("day-paper-light", CalendarLevel.Day, Triple(CalendarMonthStyle.Stacked, AppStyle.Brief, false)),
            Triple("day-terminal-dark", CalendarLevel.Day, Triple(CalendarMonthStyle.Stacked, AppStyle.Board, true)),
        )

        // Note: Robolectric ComposeTestRule allows one setContent per test; render a single reactive scene switcher!
        val activeLevel = MutableStateFlow(CalendarLevel.Year)
        val activeMonthStyle = MutableStateFlow(CalendarMonthStyle.Stacked)
        val activeAppStyle = MutableStateFlow(AppStyle.Glass)
        val activeDark = MutableStateFlow(false)
        val api = FakeApi(sampleTodos)
        val store = TasksStore(api, FakeConn(), CoroutineScope(Dispatchers.Unconfined))
        store.reloadTodos()

        rule.setContent {
            val lvl by activeLevel.collectAsState()
            val mStyle by activeMonthStyle.collectAsState()
            val aStyle by activeAppStyle.collectAsState()
            val dark by activeDark.collectAsState()
            val todos by store.todos.collectAsState()
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = aStyle) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    Box(Modifier.testTag("shot-root").width(360.dp).height(800.dp).background(PersonaTheme.palette.background)) {
                        TodoCalendar(
                            level = lvl,
                            onLevel = { activeLevel.value = it },
                            dayLevel = CalendarLevel.Day,
                            monthStyle = mStyle,
                            hourHeightDp = 52f,
                            onHourHeightChange = {},
                            anchor = LocalDate.of(2026, 11, 5),
                            onAnchor = {},
                            todos = todos,
                            sessionLookup = { key -> sessions.firstOrNull { it.key == key } },
                            showDone = true,
                            now = now,
                            onOpenTodo = {},
                            bottomPadding = 0.dp,
                            onToggleDone = { _, _ -> },
                        )
                    }
                }
            }
        }
        rule.waitForIdle()

        for ((name, lvl, cfg) in cases) {
            activeLevel.value = lvl
            activeMonthStyle.value = cfg.first
            activeAppStyle.value = cfg.second
            activeDark.value = cfg.third
            rule.waitForIdle()
            saveShot(name)
        }
        // Also capture scrolled-to-23:59 Day view in Glass light & dark
        activeLevel.value = CalendarLevel.Day
        activeAppStyle.value = AppStyle.Glass
        activeDark.value = false
        rule.waitForIdle()
        rule.onNodeWithTag("todo-calendar-entry-t13").performScrollTo()
        rule.waitForIdle()
        saveShot("day-2359-glass-light")
        activeDark.value = true
        rule.waitForIdle()
        saveShot("day-2359-glass-dark")
    }
}

/** Verifies lunar calendar labels are completely omitted in non-Simplified-Chinese locales (English). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class TodoCalendarNonChineseLunarTest {
    @get:Rule val rule = createComposeRule()

    @Test fun englishLocaleHidesLunarLabels() {
        val now = Instant.parse("2026-11-05T09:30:00Z")
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Box(Modifier.width(360.dp).height(800.dp)) {
                    TodoCalendar(
                        level = CalendarLevel.Month,
                        onLevel = {},
                        dayLevel = CalendarLevel.Day,
                        monthStyle = CalendarMonthStyle.Stacked,
                        hourHeightDp = 52f,
                        onHourHeightChange = {},
                        anchor = LocalDate.of(2026, 11, 5),
                        onAnchor = {},
                        todos = listOf(Todo("t1", title = "Review PR", dueDate = "2026-11-05")),
                        sessionLookup = { null },
                        showDone = true,
                        now = now,
                        onOpenTodo = {},
                        bottomPadding = 0.dp,
                    )
                }
            }
        }
        rule.waitForIdle()
        assertTrue(
            "English locale must not render any lunar day labels",
            rule.onAllNodesWithTag("todo-calendar-lunar-2026-11-05", useUnmergedTree = true).fetchSemanticsNodes().isEmpty(),
        )
    }
}
