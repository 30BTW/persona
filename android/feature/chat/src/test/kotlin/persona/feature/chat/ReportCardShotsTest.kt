package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.LinkAnnotation
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.TasksStore

/** Actual assistant feed rendering, with native JVM images; not emulator or device screenshots. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
class ReportCardShotsTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private val body = "Verified the fictional change.\nSee https://example.com/results and /tmp/example-check.log.\nThe original report stays intact."
    private fun report(evidence: String = """["https://example.com/metadata-only","/tmp/example-evidence.png","https://example.com/results"]""") =
        JsonCodec.decodeFromString<FeedItem>("""{"id":"report1","conversation":"main","kind":"report","ref":"task1","body":{
            "kind":"progress","text":${JsonCodec.encodeToString(String.serializer(), body)},"evidence":$evidence}}""")

    private class Api(var item: FeedItem) : TasksApi {
        override suspend fun todos() = listOf(Todo("task1", title = "Fictional verification"))
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(listOf(item))
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = "main"
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }
    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private fun host(api: Api): AssistantTaskHost {
        val store = TasksStore(api, Connection(), scope)
        store.reloadTodos()
        store.load("main")
        return AssistantTaskHost(store, "main", emptyList(), { it }, {}, { throw it }, {})
    }

    /** Brief and Board draw the report as its card; Glass as iOS's "task → @Persona" exchange (#4339 C13). */
    private fun assertOriginalBodyWithoutEvidence(glass: Boolean = false) {
        rule.onNodeWithTag(if (glass) "exchange-report" else "report-card").assertIsDisplayed()
        val node = rule.onNodeWithTag(if (glass) "exchange-text" else "report-body", useUnmergedTree = glass).assertTextEquals(body).fetchSemanticsNode()
        val annotated = node.config[SemanticsProperties.Text].single()
        assertEquals(body, annotated.text)
        assertEquals(listOf("https://example.com/results"), annotated.getLinkAnnotations(0, annotated.length)
            .mapNotNull { (it.item as? LinkAnnotation.Url)?.url })
        rule.onNodeWithText("https://example.com/metadata-only", substring = true).assertDoesNotExist()
        rule.onNodeWithText("/tmp/example-evidence.png", substring = true).assertDoesNotExist()
    }

    @Test fun theRealFeedShowsTheFullBodyAndInlineLinkInEveryStyle() {
        val host = host(Api(report()))
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                val feeds by host.tasks.feeds.collectAsStateWithLifecycle()
                Column(Modifier.testTag("shot").width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    feeds["main"].orEmpty().forEach { AssistantExtraLine(AssistantExtra.Feed(it), host) }
                }
            }
        }
        val output = File("build/report-card-shots").also { it.mkdirs() }
        val light = mutableMapOf<AppStyle, Bitmap>()
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            Snapshot.sendApplyNotifications()
            rule.waitForIdle()
            assertOriginalBodyWithoutEvidence(glass = s == AppStyle.Glass)
            rule.onNodeWithText(if (s == AppStyle.Glass) "Fictional verification → @Persona" else "Fictional verification").assertIsDisplayed()
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            if (!d) light[s] = bitmap.copy(Bitmap.Config.ARGB_8888, false)
            else assertFalse("Light and dark must differ for $s", light.getValue(s).sameAs(bitmap))
            File(output, "report-${s.name.lowercase()}-${if (d) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
        rule.onNodeWithText("Fictional verification").performClick()
        rule.runOnIdle { assertEquals(TaskSheet.Task("task1"), host.sheet.value) }
    }

    @Test fun evidenceShapeDoesNotChangeTheBodyAndMissingTasksUseTheExistingTitle() {
        val api = Api(report().copy(ref = "missing-task"))
        val host = host(api)
        rule.setContent {
            PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                val feeds by host.tasks.feeds.collectAsStateWithLifecycle()
                feeds["main"].orEmpty().forEach { AssistantExtraLine(AssistantExtra.Feed(it), host) }
            }
        }
        for (evidence in listOf("[]", "null", """{"unexpected":"https://example.com/metadata-only"}""")) {
            rule.runOnIdle {
                api.item = report(evidence).copy(ref = "missing-task")
                host.tasks.load("main", whole = true)
            }
            rule.waitForIdle()
            assertOriginalBodyWithoutEvidence()
            rule.onNodeWithText("Task").assertIsDisplayed()
        }
    }

    @Test fun todayCardShowsAvailableRows() {
        fun today(data: String) = JsonCodec.decodeFromString<FeedItem>(
            """{"id":"today","conversation":"main","kind":"today","ref":"2026-04-07","body":{$data}}"""
        )
        var item by mutableStateOf(today(""""date":"2026-04-07""""))
        val host = host(Api(item))
        var fontScale by mutableStateOf(1f)
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, fontScale)) {
                    Column(Modifier.testTag("today").width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                        AssistantExtraLine(AssistantExtra.Feed(item), host)
                    }
                }
            }
        }
        val output = File("build/today-card-shots").also { it.mkdirs() }
        fun capture(name: String) {
            Snapshot.sendApplyNotifications()
            rule.waitForIdle()
            val bitmap = rule.onNodeWithTag("today").captureToImage().asAndroidBitmap()
            File(output, "$name-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s
            dark = d
            item = today(""""date":"2026-04-07"""")
            capture("legacy")
            rule.onNodeWithText("No items to show.").assertIsDisplayed()
            item = today(""""calendar":"ready"""")
            rule.onNodeWithText("No items or upcoming meetings to show.").assertIsDisplayed()
            val due = """"due_today":[{"id":"errand","title":"Return library books"}]"""
            item = today("""$due,"calendar":"reading"""")
            rule.onNodeWithText("Checking your calendar…").assertIsDisplayed()
            rule.onNodeWithText("Return library books").assertIsDisplayed()
            item = today("""$due,"calendar":"unavailable"""")
            capture("unavailable")
            rule.onNodeWithText("Couldn’t load your calendar.").assertIsDisplayed()
            rule.onNodeWithText("Due today").assertIsDisplayed()
            item = today("""$due,"calendar":"ready","meetings":[
                {"title":"Planning","start":"2026-04-07T10:00:00Z"},
                {"title":"Design review","start":"2026-04-07T12:00:00Z"},
                {"title":"Project sync","start":"2026-04-07T14:00:00Z"},
                {"title":"Retrospective","start":"2026-04-07T16:00:00Z"}]""")
            capture("ready")
            rule.onNodeWithText("1 more meeting").assertIsDisplayed()
            rule.onNodeWithText("Planning", substring = true).assertIsDisplayed()
            rule.onNodeWithText("Return library books").assertIsDisplayed()
            rule.onNodeWithText("Couldn’t load your calendar.").assertDoesNotExist()
            fontScale = 2f
            capture("large")
            fontScale = 1f
        }
    }
}
