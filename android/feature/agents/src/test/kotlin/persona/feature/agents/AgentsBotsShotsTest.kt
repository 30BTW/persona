package persona.feature.agents

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Clock
import java.time.Duration
import java.time.Instant
import java.time.ZoneOffset
import java.time.temporal.ChronoUnit
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JSidebarColumn
import persona.core.designsystem.JSidebarSectionHeading
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.WindowLayout
import persona.core.domain.sort.AgentGrouping
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.navigation.ChatRoute
import persona.core.navigation.LocalDetailKey
import persona.feature.chat.ChatScreen

/**
 * The Bots section at the top of Agents (#41195): every state, long names and names in other scripts, one bot, twelve,
 * folded, and the list without it (as it ships); each style, light and dark. PNGs in `build/bots-shots/`.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
class AgentsBotsShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val now = Instant.now().truncatedTo(ChronoUnit.MINUTES)
    private fun ago(minutes: Long) = now.minus(Duration.ofMinutes(minutes)).toString()
    private val repo = "/home/example/site"
    private val sessions = listOf(
        """"machine_id":"laptop","session_id":"login","title":"Fix the login form","state":"working","agent":"claude","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"Updating the retry logic","updated_at":"${ago(2)}"""",
        """"machine_id":"laptop","session_id":"notes","title":"Plan the release notes","state":"unread","agent":"codex","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"Drafted the notes.","updated_at":"${ago(12)}"""",
        """"machine_id":"box","session_id":"importer","title":"Profile the importer","state":"working","agent":"claude","cwd":"/srv/api","repo_root":"/srv/api","worktree":"/srv/api","branch":"main","last_text":"Half the time goes to parsing","updated_at":"${ago(30)}"""",
    ).map { JsonCodec.decodeFromString(Session.serializer(), "{$it}") }
    private val machines = listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true, icon = "server"))

    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)
    private var shown by mutableStateOf(true)
    private val placement = MutableStateFlow(agentPlacement(SecondaryAction.DirectoryBots))

    private fun mount(bots: List<AgentBot>, pins: List<String> = emptyList()): Pair<AgentsViewModel, FakeBots> {
        val service = FakeBots(bots)
        val model = agentsModel(sessions, machines, pins, bots = service)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome,
                    LocalUIPlacementState provides if (shown) placement else MutableStateFlow(UIPlacementEditorState())) {
                    key(style) { AgentsScreen(model, NoNavigation, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC)) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        return model to service
    }

    private fun save(name: String) {
        rule.waitForIdle()
        val out = File(System.getProperty("persona.shots") ?: "build/bots-shots").also { it.mkdirs() }
        val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
        File(out, "$name-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun everyLook(name: String, ready: () -> Boolean = { true }) {
        for (next in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { style = next; dark = night }
            rule.waitUntil(5_000, ready)
            save(name)
        }
    }

    @Test fun everyStateInEveryStyle() {
        mount(botsInEveryState(now), pins = listOf("laptop/notes"))
        everyLook("bots")
        rule.runOnIdle { shown = false }
        everyLook("bots-hidden")
    }

    /** What waits, each question under its bot; two bots of one name on two computers. */
    private fun asking(): List<AgentBot> {
        fun at(minutes: Long) = now.minus(Duration.ofMinutes(minutes))
        return listOf(
            bot("Release helper", AgentBotStatus.NeedsYou, needsYou = 2, activeAt = at(3)).copy(botId = "b-1", waiting = listOf(
                BotQuestion("q1", "side1", "Blank login page", "Roll back first, or fix it forward?"),
                BotQuestion("q2", "old1", "Changelog draft", "Two entries describe the same change. Should I merge them into one line or keep both for the reviewers?", closed = true))),
            bot("Installer", AgentBotStatus.NeedsYou, agent = "codex", needsYou = 1, activeAt = at(9)).copy(botId = "b-2", waiting = listOf(
                BotQuestion("q3", "chat-Installer", ask = "Allow the package manager to run?", terminalOnly = true))),
            bot("Daily digest", agent = "grok", preview = "Nine updates since yesterday", activeAt = at(20)).copy(botId = "b-3"),
            bot("Daily digest", agent = "claude", machine = "box", session = "chat-digest-box", preview = "Nothing new", activeAt = at(50)).copy(botId = "b-3"),
        )
    }

    @Test fun questionsInEveryStyle() { mount(asking()); everyLook("bots-questions") }
    @Test @Config(qualifiers = "zh-rCN-w400dp-h1000dp-xhdpi") fun questionsInChinese() { mount(asking()); save("bots-questions-zh") }
    @Test @Config(qualifiers = "ja-w400dp-h1000dp-xhdpi") fun questionsInJapanese() { mount(asking()); save("bots-questions-ja") }
    @Test @Config(qualifiers = "en-w360dp-h1100dp-xhdpi", fontScale = 1.8f) fun questionsInLargeText() { mount(asking()); save("bots-questions-large-text") }

    /** The first two are handled in Orca only: name, state, count and place as before, and none of their words. */
    @Test fun handledInOrcaInEveryStyle() { mount(asking().mapIndexed { at, bot -> if (at < 2) bot.inOrcaOnly() else bot }); everyLook("bots-in-orca") }
    @Test @Config(qualifiers = "zh-rCN-w400dp-h1000dp-xhdpi") fun handledInOrcaInChinese() { mount(asking().map(AgentBot::inOrcaOnly)); save("bots-in-orca-zh") }

    @Test fun byComputerFoldedAndOneBot() {
        val (model, service) = mount(botsInEveryState(now))
        rule.runOnIdle { model.grouping(AgentGrouping.MachineSpace) }
        everyLook("bots-by-machine")
        rule.runOnIdle { model.foldBots() }
        everyLook("bots-folded")
        rule.runOnIdle { model.foldBots(); service.bots.value = service.bots.value.take(1) }
        everyLook("bots-one")
    }

    /** A wide window with the bot's chat open: the list in the merged sidebar, then a list of its own beside the chat. */
    @Test @Config(qualifiers = "en-w1000dp-h820dp-land-xhdpi") fun wideWindow() {
        val bots = botsInEveryState(now)
        val chat = requireNotNull(bots.first().chat)
        val open = Session(chat.machineId, chat.sessionId, agent = "claude", title = "Compare the sources", state = "needs_you", cwd = repo,
            repoRoot = repo, worktree = repo, branch = "main", updatedAt = now.toString())
        val dependencies = agentsDependencies(sessions + open, machines)
        val model = dependencies.let { AgentsViewModel(it.sessions(), it.interactions(), it.connection(), it.sender(), it.preferences(), botService = FakeBots(bots)) }
        val placement = MutableStateFlow(agentPlacement(SecondaryAction.DirectoryBots, form = UIPlacementFormFactor.Regular))
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(loading = false, items = listOf(
                Item("asked", 1, role = "user", kind = "text", text = "Compare the two papers and write me a summary.", ts = ago(9)),
                Item("answer", 2, role = "assistant", kind = "text", text = "Two sources disagree. Which one should the summary follow?", ts = ago(1)))))
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int) = emptyList<Item>()
        }
        var merged by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides placement, LocalWindowLayout provides WindowLayout(expanded = true, regular = true),
                    LocalDetailKey provides ChatRoute(chat.machineId, chat.sessionId)) {
                    key(style, merged) {
                        JSidebarColumn(sidebar = {
                            Box(Modifier.padding(horizontal = if (merged) Tokens.Space.m else Tokens.Space.flush)) {
                                AgentsScreen(model, NoNavigation, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC), sidebar = if (!merged) null else AgentsSidebarLayout(
                                    prefix = { item("chats") { JSidebarSectionHeading("Persona Chats") } }, footer = {}, waiting = emptyList(), onSearch = {},
                                    searchPick = null, onSearchPicked = {}))
                            }
                        }, width = if (merged) 340.dp else 400.dp, pageStart = if (merged) 340.dp else 400.dp, shown = true) {
                            ChatScreen(chat, chats, dependencies.sender(), dependencies.interactions(), dependencies.sessions(), onBack = {})
                        }
                    }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        rule.runOnIdle { model.openBot(bots.first(), null) }
        // Each style draws the chat anew; without this the first picture had its placeholder.
        val chatShown = { rule.onAllNodesWithText("Compare the two papers", substring = true, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty() }
        everyLook("bots-wide-merged", chatShown)
        rule.runOnIdle { merged = false }
        everyLook("bots-wide-list", chatShown)
    }

    @Test @Config(qualifiers = "en-w400dp-h1300dp-xhdpi") fun twelveBots() {
        val names = listOf("Atlas", "Birch", "Cedar", "Dune", "Ember", "Fjord", "Grove", "Harbor", "Iris", "Juniper", "Kestrel", "Lumen")
        mount(names.mapIndexed { index, name -> bot(name, agent = listOf("claude", "codex", "grok", "gemini")[index % 4],
            preview = "Finished run ${index + 1}", activeAt = now.minus(Duration.ofMinutes(7L * index + 1))) })
        everyLook("bots-twelve")
    }

    /** What a tap says of a bot whose chat no list has. The words go by themselves, so in one look alone. */
    @Test fun noChatToOpen() {
        mount(listOf(bot("mybot", preview = "All green", activeAt = now.minus(Duration.ofMinutes(5))),
            bot("Garden", purpose = "Waters the plants", session = null, activeAt = now.minus(Duration.ofHours(3)))))
        rule.onNodeWithContentDescription("Garden, ", substring = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The chat with Garden isn't open on Laptop").assertIsDisplayed()
        save("bots-no-chat")
    }

    @Test @Config(qualifiers = "zh-rCN-w400dp-h1000dp-xhdpi") fun chinese() { mount(botsInEveryState(now)); save("bots-zh") }
    @Test @Config(qualifiers = "ja-w400dp-h1000dp-xhdpi") fun japanese() { mount(botsInEveryState(now)); save("bots-ja") }
    @Test @Config(qualifiers = "en-w360dp-h1100dp-xhdpi", fontScale = 1.8f) fun largeText() { mount(botsInEveryState(now)); save("bots-large-text") }

    /** Chinese light/dark captures of invented bots with their open Home Chats, section shown and hidden (#42034). */
    @Test @Config(qualifiers = "zh-rCN-w400dp-h1000dp-xhdpi") fun botHomeChatsChinese() {
        val zhMachines = listOf(
            Machine("laptop", "工作笔记本", online = true), // i18n-ignore: invented test computer name
            Machine("box", "编译主机", online = true, icon = "server"), // i18n-ignore: invented test computer name
        )
        val zhBots = listOf(
            bot("晨报助手", AgentBotStatus.NeedsYou, agent = "claude", machine = "laptop", session = "chat-morning", // i18n-ignore: invented bot fixture
                needsYou = 1, ask = "要跳过周末的日报吗？", activeAt = now.minus(Duration.ofMinutes(1))), // i18n-ignore: invented bot fixture
            bot("审查助手", AgentBotStatus.Working, agent = "codex", machine = "laptop", session = "chat-review", // i18n-ignore: invented bot fixture
                preview = "正在检查最近的提交记录", activeAt = now.minus(Duration.ofMinutes(4))), // i18n-ignore: invented bot fixture
        )
        val zhSessions = listOf(
            """"machine_id":"laptop","session_id":"chat-morning","title":"晨报助手","state":"needs_you","agent":"claude","cwd":"/home/example/bots/morning","repo_root":"/home/example/bots/morning","worktree":"/home/example/bots/morning","last_text":"要跳过周末的日报吗？","updated_at":"${ago(1)}","bot":{"id":"bot-morning","name":"晨报助手","home":true}""", // i18n-ignore: invented Chinese fixture
            """"machine_id":"laptop","session_id":"chat-review","title":"审查助手","state":"working","agent":"codex","cwd":"/home/example/bots/review","repo_root":"/home/example/bots/review","worktree":"/home/example/bots/review","last_text":"正在检查最近的提交记录","updated_at":"${ago(4)}","bot":{"id":"bot-review","name":"审查助手","home":true}""", // i18n-ignore: invented Chinese fixture
            """"machine_id":"laptop","session_id":"login","title":"修复登录表单重试逻辑","state":"working","agent":"claude","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"正在补齐边界单元测试","updated_at":"${ago(3)}"""", // i18n-ignore: invented Chinese fixture
            """"machine_id":"laptop","session_id":"notes","title":"整理发布说明","state":"unread","agent":"codex","cwd":"$repo","repo_root":"$repo","worktree":"$repo","branch":"main","last_text":"已起草 v2.4 变更清单","updated_at":"${ago(15)}"""", // i18n-ignore: invented Chinese fixture
            """"machine_id":"box","session_id":"importer","title":"排查导入器耗时","state":"working","agent":"claude","cwd":"/srv/api","repo_root":"/srv/api","worktree":"/srv/api","branch":"main","last_text":"一半时间花在解析阶段","updated_at":"${ago(25)}"""", // i18n-ignore: invented Chinese fixture
        ).map { JsonCodec.decodeFromString(Session.serializer(), "{$it}") }
        val service = FakeBots(zhBots)
        val model = agentsModel(zhSessions, zhMachines, bots = service)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome,
                    LocalUIPlacementState provides if (shown) placement else MutableStateFlow(UIPlacementEditorState())) {
                    key(style) { AgentsScreen(model, NoNavigation, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC)) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        for (night in listOf(false, true)) {
            rule.runOnIdle { style = AppStyle.Glass; dark = night; shown = true }
            rule.waitUntil(5_000) { model.page.value.botsShown }
            save("bot-chats-zh-shown")
            rule.runOnIdle { style = AppStyle.Glass; dark = night; shown = false }
            rule.waitUntil(5_000) { !model.page.value.botsShown }
            save("bot-chats-zh-hidden")
        }
    }
}
