package persona.feature.agents

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.isPopup
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import java.time.LocalDateTime
import java.time.ZoneId
import java.util.TimeZone
import org.junit.After
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Direction
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTree
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TodoListGrouping

/**
 * Visual verification screenshots for By due date (#23786) at phone width (360dp), light & dark, en & zh-Hans,
 * covering Overdue (danger red header), Today, Later, Needs you at top, Someday/Done folded below, and the
 * Group by menu expanded across styles.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class TodoDueGroupingShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/i18n-shots").also { it.mkdirs() }

    private val defaultZone = TimeZone.getDefault()
    @Before fun setShanghai() = TimeZone.setDefault(TimeZone.getTimeZone("Asia/Shanghai"))
    @After fun restoreZone() = TimeZone.setDefault(defaultZone)

    private val zone = ZoneId.of("Asia/Shanghai")
    private val now: Instant = LocalDateTime.of(2026, 12, 14, 15, 0).atZone(zone).toInstant()
    private fun ago(minutes: Long) = now.minusSeconds(minutes * 60).toString()
    private fun at(day: Int, hour: Int) = LocalDateTime.of(2026, 12, day, hour, 0).atZone(zone).toInstant().toString()

    private fun view(
        section: TodoListSection,
        phase: TodoPhase = TodoPhase.Todo,
        reason: TodoReason = TodoReason.Rest,
        rank: Int = 0,
    ) = TodoSummary(phase = phase, section = section, reason = reason, rank = rank)

    private fun fixture(zh: Boolean): Triple<List<Todo>, List<Session>, TodoBoardProjection> {
        val sessions = listOf(
            Session("mac", "s1", title = if (zh) "审批发布窗口" else "Release window", state = "needs_you", updatedAt = ago(10)),
            Session("mac", "s2", title = if (zh) "修复崩溃" else "Fix widget crash", state = "working", updatedAt = ago(4)),
        )
        val todos = listOf(
            Todo(
                id = "t_over_1",
                title = if (zh) "续期 API 证书" else "Renew API certificate",
                dueDate = "2026-12-12",
                priority = "high",
                updatedAt = ago(120),
                createdAt = ago(4000),
                view = view(TodoListSection.Todo, rank = 1),
            ),
            Todo(
                id = "t_today_1",
                title = if (zh) "确认本周发布窗口" else "Approve release window",
                agents = listOf(TodoAgent("mac", "s1", linkedAt = ago(60))),
                ask = TodoAsk(verdict = if (zh) "等待确认今晚灰度窗口" else "Confirm tonight's rollout window"),
                dueDate = "2026-12-14",
                updatedAt = ago(10),
                createdAt = ago(800),
                view = view(TodoListSection.NeedsYou, TodoPhase.NeedsYou, TodoReason.OwnerDecides, rank = 0),
            ),
            Todo(
                id = "t_today_2",
                title = if (zh) "整理周报数据" else "Prepare weekly metrics",
                dueDate = "2026-12-14",
                updatedAt = ago(35),
                createdAt = ago(1400),
                view = view(TodoListSection.Todo, rank = 2),
            ),
            Todo(
                id = "t_later_1",
                title = if (zh) "修复横屏小组件布局" else "Fix landscape widget layout",
                agents = listOf(TodoAgent("mac", "s2", linkedAt = ago(40))),
                dueDate = "2026-12-18",
                updatedAt = ago(4),
                createdAt = ago(900),
                view = view(TodoListSection.Working, TodoPhase.Working, TodoReason.AgentRunning, rank = 3),
            ),
            Todo(
                id = "t_later_2",
                title = if (zh) "调研离线同步缓存" else "Research offline cache",
                updatedAt = ago(300),
                createdAt = ago(3000),
                view = view(TodoListSection.Todo, rank = 4),
            ),
            Todo(
                id = "t_someday",
                title = if (zh) "尝试新主题配色" else "Explore new theme palette",
                updatedAt = ago(8000),
                createdAt = ago(9000),
                view = view(TodoListSection.Someday, TodoPhase.Someday, TodoReason.Deferred, rank = 5),
            ),
            Todo(
                id = "t_done",
                title = if (zh) "完成深色模式验收" else "Verify dark mode contrast",
                doneAt = ago(1500),
                doneBy = "user",
                updatedAt = ago(1500),
                createdAt = ago(5000),
                view = view(TodoListSection.Done, TodoPhase.Done, TodoReason.Completed, rank = 6),
            ),
        )
        val board = TodoBoardProjection(
            due = TodoBoardDue(
                groups = listOf(
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.Overdue,
                        totalCount = 1,
                        visibleCount = 1,
                        todoIds = listOf(TodoID("t_over_1")),
                    ),
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.DueToday,
                        totalCount = 2,
                        visibleCount = 2,
                        todoIds = listOf(TodoID("t_today_2"), TodoID("t_today_1")),
                    ),
                    TodoBoardDueGroup(
                        key = TodoBoardDueKey.Later,
                        totalCount = 2,
                        visibleCount = 2,
                        todoIds = listOf(TodoID("t_later_1"), TodoID("t_later_2")),
                    ),
                ),
                nextBoundary = "2026-12-15T00:00:00+08:00",
                zone = "Asia/Shanghai",
            ),
        )
        return Triple(todos, sessions, board)
    }

    private fun renderAndSave(
        name: String,
        zh: Boolean,
        dark: Boolean,
        style: AppStyle = AppStyle.Glass,
        openMenu: Boolean = false,
        heightDp: Int = 920,
    ) {
        val context = ApplicationProvider.getApplicationContext<Context>()
        TodoListPrefs(context).grouping = TodoListGrouping.DueDate
        val (todos, sessions, board) = fixture(zh)
        val directions = DirectionTree(
            directions = listOf(Direction("d1", if (zh) "版本发布" else "Release", tasks = listOf(DirectionTask("t_today_1")))),
        )
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                Box(
                    Modifier
                        .testTag("due-shot")
                        .width(360.dp)
                        .height(heightDp.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    TodosScreen(
                        todos = todos,
                        sessions = sessions,
                        tasks = null,
                        onBack = {},
                        onOpenTodo = {},
                        now = now,
                        directions = directions,
                        board = board,
                    )
                }
            }
        }
        rule.waitForIdle()
        val bitmap: Bitmap = if (openMenu) {
            rule.onNodeWithTag("todos-filter").performClick()
            rule.waitForIdle()
            val page = rule.onNodeWithTag("due-shot").captureToImage().asAndroidBitmap()
            val menu = rule.onNode(isPopup()).captureToImage().asAndroidBitmap()
            val p = rule.onNodeWithTag("due-shot").fetchSemanticsNode().positionOnScreen
            val m = rule.onNode(isPopup()).fetchSemanticsNode().positionOnScreen
            val combined = page.copy(Bitmap.Config.ARGB_8888, true)
            Canvas(combined).drawBitmap(menu, m.x - p.x, m.y - p.y, null)
            combined
        } else {
            rule.onNodeWithTag("due-shot").captureToImage().asAndroidBitmap()
        }
        File(out(), "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1420dp-xhdpi")
    @Test fun dueEnLight() = renderAndSave("due_en_light", zh = false, dark = false, heightDp = 1420)

    @Config(sdk = [35], qualifiers = "en-w360dp-h1420dp-xhdpi")
    @Test fun dueEnDark() = renderAndSave("due_en_dark", zh = false, dark = true, heightDp = 1420)

    @Config(sdk = [35], qualifiers = "zh-w360dp-h1420dp-xhdpi")
    @Test fun dueZhLight() = renderAndSave("due_zh_light", zh = true, dark = false, heightDp = 1420)

    @Config(sdk = [35], qualifiers = "zh-w360dp-h1420dp-xhdpi")
    @Test fun dueZhDark() = renderAndSave("due_zh_dark", zh = true, dark = true, heightDp = 1420)

    @Config(sdk = [35], qualifiers = "en-w360dp-h920dp-xhdpi")
    @Test fun dueMenuEnLight() = renderAndSave("due_menu_en_light", zh = false, dark = false, openMenu = true)

    @Config(sdk = [35], qualifiers = "zh-w360dp-h920dp-xhdpi")
    @Test fun dueMenuZhDark() = renderAndSave("due_menu_zh_dark", zh = true, dark = true, openMenu = true)

    @Config(sdk = [35], qualifiers = "zh-w360dp-h1420dp-xhdpi")
    @Test fun dueBriefLight() = renderAndSave("due_brief_light", zh = true, dark = false, style = AppStyle.Brief, heightDp = 1420)

    @Config(sdk = [35], qualifiers = "en-w360dp-h1420dp-xhdpi")
    @Test fun dueBoardDark() = renderAndSave("due_board_dark", zh = false, dark = true, style = AppStyle.Board, heightDp = 1420)
}
