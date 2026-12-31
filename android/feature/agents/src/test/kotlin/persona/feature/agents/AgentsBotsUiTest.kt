package persona.feature.agents

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertHasClickAction
import androidx.compose.ui.test.assertHasNoClickAction
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Clock
import java.time.Duration
import java.time.Instant
import java.time.ZoneOffset
import java.time.temporal.ChronoUnit
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.inOrcaOnly
import persona.core.navigation.ConversationKind
import persona.core.contracts.CoreText
import persona.core.contracts.FoldedAs
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentListDisplay
import persona.core.domain.sort.AgentQuickFilter
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.navigation.AppTab
import persona.core.navigation.ChatRoute
import persona.core.navigation.LocalDetailKey
import persona.core.navigation.Navigator

/** The Bots section on the screen (#41195): hidden until it is turned on, read as one row each, opening the bot's own chat. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
class AgentsBotsUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val now = Instant.now().truncatedTo(ChronoUnit.MINUTES)
    private val service = FakeBots(botsInEveryState(now))
    private val placement = MutableStateFlow(agentPlacement(SecondaryAction.DirectoryBots))
    private val opened = mutableListOf<NavKey>()
    private val detail = mutableStateOf<NavKey?>(null)
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) { opened += key; detail.value = key }
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }
    private lateinit var model: AgentsViewModel

    private fun show(style: AppStyle = AppStyle.Glass, sidebar: AgentsSidebarLayout? = null, twoPanes: Boolean = false,
        sessions: SessionsRepository? = null, interactions: InteractionCenter? = null) {
        // The bot's chat is a session of its computer like any other, so the list below has it too.
        model = agentsModel(listOf(Session("laptop", "chat-Research bot", title = "Compare the sources", state = "needs_you"),
            Session("laptop", "login", title = "Fix the login form", state = "working")), listOf(Machine("laptop", "Laptop", online = true)), bots = service)
        if (sessions != null && interactions != null) model = agentsDependencies(emptyList(), emptyList(), emptyList(), emptyList()).let {
            AgentsViewModel(sessions, interactions, it.connection(), it.sender(), it.preferences(), botService = service)
        }
        rule.setContent {
            PersonaTheme(style = style, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome, LocalUIPlacementState provides placement,
                    LocalDetailKey provides detail.value.takeIf { twoPanes }) {
                    Box(Modifier.width(400.dp)) { AgentsScreen(model, navigator, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC), sidebar = sidebar) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        rule.waitForIdle()
    }

    private fun row(name: String) = rule.onNode(SemanticsMatcher("reads $name first") { node ->
        node.config.getOrNull(SemanticsProperties.ContentDescription).orEmpty().any { it.startsWith("$name, ") }
    })

    @Test fun itShipsHiddenAndAsksTheHubOnlyWhileItIsShown() {
        placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden)
        show()
        rule.onNodeWithText("Bots").assertDoesNotExist()
        assertEquals("a phone that does not show them asks for nothing", 0, service.reads.get())
        rule.runOnIdle { placement.value = agentPlacement(SecondaryAction.DirectoryBots) }
        rule.waitUntil(5_000) { service.following.get() == 1 }
        rule.onNodeWithText("Bots").assertIsDisplayed()
        rule.runOnIdle { placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden) }
        rule.waitUntil(5_000) { service.following.get() == 0 }
        rule.onNodeWithText("Bots").assertDoesNotExist()
    }

    @Test fun talkBackReadsARowAsOneSentence() {
        show()
        for (sentence in listOf(
            "Research bot, Needs you, 2, Two sources disagree. Which one should the summary follow?",
            "mybot, Working, Just now",
            "晨报机器人, Idle, 今天的晨报已经写好，共 6 条, 42 min ago", // i18n-ignore: a bot's own name and words
            "Release notes and changelog helper for every repository, Idle, Drafts the release notes from merged work, 3 hr ago",
            "レビュー当番, Paused, 1 day ago", // i18n-ignore: a bot's own name
            "Garden, Offline, 6 days ago",
        )) rule.onNodeWithContentDescription(sentence).assertIsDisplayed().assertHasClickAction().assertHeightIsAtLeast(48.dp)
        rule.onNodeWithContentDescription("6 bots", useUnmergedTree = true).assertExists()
        // Above the list's own count and sections.
        assert(row("Garden").getBoundsInRoot().bottom <= rule.onNodeWithTag("agents-session-count").getBoundsInRoot().top)
    }

    @Test fun aTapOpensTheComputersOrdinaryChatAndWithoutOneSaysSo() {
        service.bots.value = listOf(bot("mybot"), bot("Garden", machine = "laptop", session = null))
        show()
        row("mybot").performClick()
        assertEquals(listOf<NavKey>(ChatRoute("laptop", "chat-mybot", kind = ConversationKind.Agent)), opened)
        row("Garden").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The chat with Garden isn't open on Laptop").assertIsDisplayed()
        assertEquals(1, opened.size)
    }

    private fun asking() = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 5).copy(botId = "b-1", waiting = listOf(
        BotQuestion("q1", "side", "Paint", "Which color?"), BotQuestion("q2", "chat-Research bot", ask = "Which source?"),
        BotQuestion("q3", "old", "Sketch", closed = true), BotQuestion("q4", "chat-term", "Install", "Allow it?", terminalOnly = true),
        BotQuestion("q5", chatTitle = "Budget", ask = "Proceed?")))

    /** Every question has a row that says where it was asked, and opens that chat; the bot's own row still opens its main one. */
    @Test fun everyQuestionLeadsToTheChatThatAskedIt() {
        service.bots.value = listOf(asking())
        show()
        val agent = ConversationKind.Agent
        val rows = listOf(
            "Research bot, Which color?, Asked in “Paint”" to ChatRoute("laptop", "side", agent),
            "Research bot, Which source?, Asked in the main chat" to ChatRoute("laptop", "chat-Research bot", agent),
            "Research bot, Needs you, Asked in “Sketch” · Closed" to ChatRoute("laptop", "old", agent, side = true),
            "Research bot, Allow it?, Asked in “Install” · Answer it in Orca" to ChatRoute("laptop", "chat-term", agent),
        )
        for ((spoken, route) in rows) {
            rule.onNodeWithContentDescription(spoken).assertIsDisplayed().assertHeightIsAtLeast(48.dp).performClick()
            assertEquals(spoken, route, opened.last())
        }
        assertEquals(4, opened.size)
        rule.onNodeWithContentDescription("Research bot, Proceed?, Asked in “Budget” · Open Orca on Laptop to answer").assertIsDisplayed().assertHasNoClickAction()
        rule.onNodeWithContentDescription("Research bot, Needs you, 5").performClick()
        assertEquals(ChatRoute("laptop", "chat-Research bot", agent), opened.last())
    }

    /** The closed chat's own row decides what a question's row and its card say; the question's mark follows it. */
    @Test fun aClosedChatsCardSaysWhereItsAnswerGoesAndIsAnsweredFromTheList() {
        service.bots.value = listOf(bot("Helper", AgentBotStatus.NeedsYou, needsYou = 1, session = "home2").copy(botId = "b-1", waiting = listOf(BotQuestion("q1", "home1", ask = "Which color?"))))
        val home = Session("laptop", "home2", title = "Helper", status = "idle", bot = SessionBot("b-1", "Helper", home = true))
        val closed = Session("laptop", "home1", status = "offline", state = "needs_you", bot = SessionBot("b-1", "Helper", untitled = true))
        val rows = MutableStateFlow(listOf(home, closed))
        // An older hub's card names no bot; the row beside it does, and the answer is still for the card as the hub has it.
        val card = Interaction("q1", machineId = "laptop", sessionId = "home1", kind = "question", agent = "claude",
            questions = listOf(Question("Which color?", options = listOf(QuestionOption("Red"), QuestionOption("Blue")))))
        val cards = MutableStateFlow(listOf(card))
        val answered = mutableListOf<Interaction>()
        show(sessions = object : SessionsRepository {
            override val sessions = rows
            override val machines = MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override suspend fun refresh() = Unit
        }, interactions = object : InteractionCenter {
            override val pending = cards
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun resolveOccurrence(interaction: Interaction, resolution: Resolution, handoffCard: Boolean): ResolveOutcome { answered += interaction; return ResolveOutcome() }
        })
        val note = "This chat is closed. Your answer goes to Helper's main chat."
        fun says(there: Boolean) { rule.waitForIdle(); rule.onAllNodesWithText(note, useUnmergedTree = true).fetchSemanticsNodes().let { assertEquals(there, it.isNotEmpty()) } }
        says(true)
        rule.onNodeWithText("${CoreText.of(CoreText.Key.BotChatEarlier).shown} · Laptop", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithContentDescription("Helper, Which color?, Asked in another chat · Closed").assertExists()
        // Being opened by a message from here, and open again.
        service.reopening.value = setOf(closed.key); says(false)
        service.reopening.value = emptySet(); says(true)
        rows.value = listOf(home, closed.copy(status = "working")); says(false)
        rule.onNodeWithText("${CoreText.of(CoreText.Key.BotChatNew).shown} · Laptop", useUnmergedTree = true).assertIsDisplayed()
        rows.value = listOf(home, closed); says(true)
        // The card was sent while its chat was the main one, and still says so.
        val stale = card.copy(bot = SessionBot("b-1", "Helper", home = true), sessionTitle = "Helper")
        cards.value = listOf(stale); says(true)
        rule.onNodeWithText("${CoreText.of(CoreText.Key.BotChatEarlier).shown} · Laptop", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Red").performClick(); rule.waitForIdle()
        assertEquals("the hub's own card, once", listOf(stale), answered)
    }

    /** The list goes on naming the chat; its card, and the sheet opened from it, do so only while the hub's own card does. */
    @Config(application = RequestSheetTestApplication::class)
    @Test fun aCardIsCalledWhatTheHubPutsOnItAndNotWhatTheListCallsItsChat() {
        val side = SessionBot("b-1", "Helper")
        val row = Session("laptop", "side", title = "Trip", status = "blocked", state = "needs_you", bot = side)
        val allowed = Interaction("q1", machineId = "laptop", sessionId = "side", sessionTitle = "Trip", kind = "question", agent = "claude", createdAt = "2026-12-30T09:00:00Z",
            questions = listOf(Question("Which color?", options = listOf(QuestionOption("Red"), QuestionOption("Blue")))), bot = side)
        val cards = MutableStateFlow(listOf(allowed))
        // The bot's own row names the chat of each question, whatever the hub lets the card say.
        service.bots.value = listOf(bot("Helper", AgentBotStatus.NeedsYou, needsYou = 1, session = "home").copy(botId = "b-1", waiting = listOf(BotQuestion("i1", "side", "Trip", "Which color?"))))
        fun line(place: String) = rule.onNodeWithContentDescription("Helper, Which color?, $place").assertIsDisplayed()
        show(sessions = object : SessionsRepository {
            override val sessions = MutableStateFlow(listOf(row))
            override val machines = MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override suspend fun refresh() = Unit
        }, interactions = object : InteractionCenter {
            override val pending = cards
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        })
        fun count(text: String): Int { rule.waitForIdle(); return rule.onAllNodesWithText(text, useUnmergedTree = true).fetchSemanticsNodes().size }
        assertEquals(1, count("Trip · Laptop"))
        assertTrue("the list names it", count("Trip") >= 1)
        line("Asked in “Trip”")
        // Kept back, called by the hub's word for none, and by an older hub that names no bot.
        for (kept in listOf(allowed.copy(sessionTitle = null), allowed.copy(sessionTitle = "Persona", bot = null))) {
            cards.value = listOf(kept)
            assertEquals(0, count("Trip · Laptop"))
            assertTrue("the list still does", count("Trip") >= 1)
            line("Asked in another chat").performClick()
            assertEquals("and it still opens the chat that asked", ChatRoute("laptop", "side", ConversationKind.Agent), opened.last())
        }
        cards.value = listOf(allowed)
        rule.onNodeWithText("Trip · Laptop", useUnmergedTree = true).performClick()
        assertEquals("the sheet", 1, count("Helper · Trip"))
        cards.value = listOf(allowed.copy(sessionTitle = null))
        assertEquals(0, count("Helper · Trip"))
        assertEquals("the sheet and the bot's own row", 2, count("Helper"))
        // It ends meanwhile: the sheet stays for a look, with what the hub last put on the card.
        cards.value = emptyList()
        assertEquals(0, count("Helper · Trip"))
    }

    /** Handled in Orca only (#51008): row and cards stand where they stood, say none of it, and offer no answer in the list or on the sheet. */
    @Config(application = RequestSheetTestApplication::class)
    @Test fun aBlockedBotsRowAndCardsAreToReadOnlyAndWithoutTheirWords() {
        val side = SessionBot("b-1", "Helper")
        val question = Interaction("q1", machineId = "laptop", sessionId = "side", sessionTitle = "Trip", kind = "question", agent = "claude", createdAt = "2026-12-30T09:00:00Z",
            questions = listOf(Question("Which color?", options = listOf(QuestionOption("Red"), QuestionOption("Blue")))), bot = side)
        val permission = question.copy(id = "p1", sessionId = "other", kind = "permission", questions = null, toolName = "Bash", summary = "rm -rf build", createdAt = "2026-12-30T09:01:00Z")
        val open = bot("Helper", AgentBotStatus.NeedsYou, needsYou = 2, ask = "Which color?", session = "home").copy(botId = "b-1", waiting = listOf(BotQuestion("i1", "side", "Trip", "Which color?")))
        service.bots.value = listOf(open)
        val cards = MutableStateFlow(listOf(question, permission))
        val answers = mutableListOf<String>()
        show(sessions = object : SessionsRepository {
            override val sessions = MutableStateFlow(emptyList<Session>())
            override val machines = MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override suspend fun refresh() = Unit
        }, interactions = object : InteractionCenter {
            override val pending = cards
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) { answers += id }
        })
        fun count(text: String): Int { rule.waitForIdle(); return rule.onAllNodesWithText(text, substring = true, useUnmergedTree = true).fetchSemanticsNodes().size }
        val words = listOf("Which color?", "Red", "rm -rf build", "Trip")
        for (word in words) assertTrue("before: $word", count(word) > 0)
        val waiting = rule.onNodeWithTag("agents-status-1").fetchSemanticsNode().config[SemanticsProperties.ContentDescription].single()
        service.bots.value = listOf(open.inOrcaOnly()); cards.value = listOf(question.inOrcaOnly(), permission.inOrcaOnly())
        for (word in words + listOf("Allow", "Deny", "Tool")) assertEquals(word, 0, count(word))
        assertEquals("counted as before", waiting, rule.onNodeWithTag("agents-status-1").fetchSemanticsNode().config[SemanticsProperties.ContentDescription].single())
        assertEquals("both cards say where", 2, count("Only Orca can accept this answer."))
        rule.onNodeWithContentDescription("Helper, Needs you, Open Orca on Laptop to answer").assertHasNoClickAction()
        shot("bots-in-orca-cards")
        rule.onNodeWithContentDescription("Helper, Needs you, 2").performClick(); rule.waitForIdle()
        assertEquals(emptyList<NavKey>(), opened)
        assertTrue(count("Helper is handled in Orca") > 0)
        rule.onNodeWithText("Helper has a question", useUnmergedTree = true).performClick()
        for (word in words + listOf("Submit", "Send", "Open terminal")) assertEquals("the sheet: $word", 0, count(word))
        // The hub starts again and does not put it up any more: nobody has handled it.
        val said = count("Only Orca can accept this answer.")
        cards.value = emptyList()
        assertEquals("the sheet goes on saying where", said - 2, count("Only Orca can accept this answer."))
        for (word in listOf("Handled", "history")) assertEquals(word, 0, count(word))
        assertEquals(emptyList<String>(), answers)
    }

    private fun shot(name: String) {
        val out = java.io.File(System.getProperty("persona.shots") ?: "build/bots-shots").also { it.mkdirs() }
        java.io.File(out, "$name.png").outputStream().use { rule.onRoot().captureToImage().asAndroidBitmap().compress(android.graphics.Bitmap.CompressFormat.PNG, 100, it) }
    }

    /**
     * The name in a question's line is the bot's row's to give and to take back (#50636), as the hub sends it: the list has a name
     * for the chat throughout, and so has the bot of the same ids on another computer.
     */
    @Test fun aQuestionsLineHasTheNameTheBotsRowGivesItNowAndNoOther() {
        fun row(machine: String, ask: String, title: String) = """{"id":"bot_a:endpoint","title":"Helper","bot":{"botId":"b-1","machineId":"$machine","sessionId":"home",
            "status":"needs_you","needsYou":1,"waiting":[{"id":"i1","sessionId":"side","ask":"$ask"$title}]}}"""
        fun send(title: String) { service.bots.value = AgentBot.decodeList("""{"sessions":[${row("laptop", "Which color?", title)},${row("box", "Which size?", ""","chatTitle":"Trip"""")}]}""") }
        val side = SessionBot("b-1", "Helper")
        val chat = Session("laptop", "side", title = "Trip", status = "blocked", state = "needs_you", bot = side)
        val card = Interaction("q1", machineId = "laptop", sessionId = "side", sessionTitle = "Trip", kind = "question", agent = "claude", questions = listOf(Question("Which color?")), bot = side)
        val cards = MutableStateFlow(emptyList<Interaction>())
        val given = ""","chatTitle":"Trip""""
        send(given)
        show(sessions = object : SessionsRepository {
            override val sessions = MutableStateFlow(listOf(chat, chat.copy(machineId = "box")))
            override val machines = MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Studio", online = true)))
            override suspend fun refresh() = Unit
        }, interactions = object : InteractionCenter {
            override val pending = cards
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        })
        fun counted() = rule.onNodeWithTag("agents-status-1").fetchSemanticsNode().config[SemanticsProperties.ContentDescription].single()
        fun line(what: String, place: String) {
            rule.waitForIdle()
            for ((spoken, machine) in listOf("Helper, Which color?, $place" to "laptop", "Helper, Which size?, Asked in “Trip”" to "box")) {
                assertEquals("$what: $spoken", 1, rule.onAllNodes(hasContentDescription(spoken)).fetchSemanticsNodes().size)
                rule.onNodeWithContentDescription(spoken).performClick()
                assertEquals("$what: the chat that asked", ChatRoute(machine, "side", ConversationKind.Agent), opened.last())
            }
        }
        line("given", "Asked in “Trip”")
        val before = counted()
        for (gone in listOf("", ""","chatTitle":""""", ""","chatTitle":" """", ""","chatTitle":null""")) {
            send(gone)
            line("no card, row sent with <$gone>", "Asked in another chat")
            assertEquals(before, counted())
        }
        send(given); line("given again", "Asked in “Trip”")
        send(""","chatTitle":"Colors""""); line("called something else", "Asked in “Colors”")
        // Its card has a name while the row has none: the card's is the card's.
        cards.value = listOf(card)
        send(""); line("a card with a name", "Asked in another chat")
        val asking = counted()
        send(given); line("both named", "Asked in “Trip”")
        // A hub that keeps the card's back and does not yet do so in the row.
        cards.value = listOf(card.copy(sessionTitle = null)); line("a card without a name", "Asked in another chat")
        assertEquals(asking, counted())
        // The card knows first that nobody has named the chat: the list's row still has a name, and no word of it.
        cards.value = listOf(card.copy(sessionTitle = null, bot = side.copy(untitled = true))); line("a card of a chat nobody has named", "Asked in another chat")
        cards.value = listOf(card); line("named again", "Asked in “Trip”")
    }

    @Test fun likeNamedBotsSayWhichComputerTheyAreOn() {
        service.bots.value = listOf(bot("Helper"), bot("Helper", machine = "box", session = "chat-box").copy(machineName = "Studio"), bot("Garden"))
        show()
        rule.onNodeWithContentDescription("Helper, Laptop, Idle").assertIsDisplayed()
        rule.onNodeWithContentDescription("Helper, Studio, Idle").assertIsDisplayed().performClick()
        assertEquals(ChatRoute("box", "chat-box", ConversationKind.Agent), opened.single())
        rule.onNodeWithContentDescription("Garden, Idle").assertIsDisplayed()
    }

    /** The filter is there for a bot that waits in its main chat, which has no row of its own, and counts it once. */
    @Test fun theNeedsYouFilterCountsAWaitingBot() {
        service.bots.value = listOf(bot("mybot"), bot("Garden", AgentBotStatus.NeedsYou, needsYou = 3).copy(botId = "b-2"))
        show()
        // "Compare the sources" waits in the list; Garden's chat has no row there.
        fun chip() = rule.onNode(hasTestTag("agents-status-1") and hasContentDescription("Needs you 2"))
        chip().assertExists()
        rule.runOnIdle { model.filter(AgentQuickFilter.NeedsYou) }
        rule.waitForIdle()
        chip().assertExists()
        row("Garden").assertIsDisplayed()
        row("mybot").assertDoesNotExist()
    }

    /** Two questions wait in one row of the badge, and in none once that is quiet. Each still leads to the chat that asked it. */
    @Test fun theNeedsYouFilterCountsABotsChatsAsTheTabsBadgeDoes() {
        service.bots.value = listOf(bot("Helper", AgentBotStatus.NeedsYou, needsYou = 2, session = "home").copy(botId = "b-1",
            waiting = listOf(BotQuestion("i1", "side", "Paint", "Which color?"), BotQuestion("i2", "home", ask = "Which source?"))))
        val home = Session("laptop", "home", title = "Helper", status = "blocked", state = "needs_you", bot = SessionBot("b-1", "Helper", home = true))
        val rows = MutableStateFlow(listOf(home, home.copy(sessionId = "side", title = "Paint", foldedUnder = "home", foldedAs = FoldedAs.SIDE, bot = SessionBot("b-1", "Helper"))))
        fun card(id: String, chat: String, title: String, under: String? = null) = Interaction(id, machineId = "laptop", sessionId = chat, sessionTitle = title, foldedUnder = under,
            foldedAs = under?.let { FoldedAs.SIDE }, kind = "question", agent = "claude", questions = listOf(Question("Which?")))
        show(sessions = object : SessionsRepository {
            override val sessions = rows
            override val machines = MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override suspend fun refresh() = Unit
        }, interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(listOf(card("q1", "side", "Paint", under = "home"), card("q2", "home", "Helper")))
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        })
        fun chip(says: String) = assertEquals(says, rule.onNodeWithTag("agents-status-1").fetchSemanticsNode().config[SemanticsProperties.ContentDescription].joinToString())
        fun leads(spoken: String, chat: String) {
            rule.onNodeWithContentDescription(spoken).assertIsDisplayed().performClick()
            assertEquals(chat, (opened.last() as ChatRoute).sessionId)
        }
        chip("Needs you 1")
        leads("Helper, Which color?, Asked in “Paint”", "side")
        rows.value = rows.value.map { if (it.key == home.key) it.copy(quiet = true) else it }
        rule.waitForIdle()
        // A filter that would keep nothing the badge counts is not offered.
        rule.onNode(hasTestTag("agents-status-1") and hasContentDescription("Needs you", substring = true)).assertDoesNotExist()
        leads("Helper, Which color?, Asked in “Paint”", "side")
        leads("Helper, Which source?, Asked in the main chat", "home")
    }

    @Test fun aSearchThatOnlyABotAnswersIsNoEmptyList() {
        show()
        rule.runOnIdle { model.query("garden") }
        rule.waitForIdle()
        row("Garden").assertIsDisplayed()
        row("mybot").assertDoesNotExist()
        rule.onNodeWithText("Nothing found for", substring = true).assertDoesNotExist()
        rule.runOnIdle { model.query("nothing like it") }
        rule.waitForIdle()
        rule.onNodeWithText("Bots").assertDoesNotExist()
        rule.onNodeWithText("Nothing found for", substring = true).assertIsDisplayed()
        rule.runOnIdle { model.query(""); model.filter(AgentQuickFilter.Working) }
        rule.waitForIdle()
        rule.onNodeWithText("Bots").assertDoesNotExist()
    }

    @Test fun theHeadingFoldsTheRowsAndKeepsWhatWaits() {
        show()
        rule.onNodeWithText("Bots").performClick()
        rule.waitForIdle()
        row("Garden").assertDoesNotExist()
        rule.onNodeWithContentDescription("1 Needs you", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Bots").performClick()
        rule.waitForIdle()
        row("Garden").assertIsDisplayed()
    }

    /** The list holds the hub's pushes back while it settles after a scroll (AgentsFeedHold.kt), but not the user's own fold. */
    @Test fun aFoldDoesNotWaitForTheListToSettle() {
        service.bots.value = List(14) { bot("Bot $it", activeAt = now) }
        show()
        rule.mainClock.autoAdvance = false
        rule.onRoot().performTouchInput { down(center); moveBy(Offset(0f, -viewConfiguration.touchSlop - 40f)); up() }
        rule.mainClock.advanceTimeBy(64)
        rule.runOnIdle { service.bots.value = service.bots.value.map { it.copy(preview = "Pushed meanwhile") } }
        rule.mainClock.advanceTimeBy(64)
        rule.onNodeWithContentDescription("Pushed meanwhile", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Bots").performClick()
        rule.mainClock.advanceTimeBy(64)
        row("Bot 3").assertDoesNotExist()
        rule.mainClock.autoAdvance = true
    }

    @Test fun glassRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Glass)
    @Test fun briefRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Brief)
    @Test fun boardRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Board)

    /** The hub's answer changes what rows say, in whatever script, and none of what is under them moves. */
    private fun rowsKeepTheirPlace(style: AppStyle) {
        val ago = now.minus(Duration.ofMinutes(5))
        val quiet = listOf(bot("Research bot", activeAt = ago), bot("mybot", preview = "All green", activeAt = ago), bot("Garden", activeAt = ago))
        service.bots.value = quiet
        show(style)
        fun place() = rule.onNodeWithTag("agents-session-count").getBoundsInRoot().top
        val before = place()
        val changes = mapOf(
            "a question" to quiet.map { it.copy(status = AgentBotStatus.NeedsYou, ask = "Which one?") },
            "a count" to quiet.map { it.copy(needsYou = 128) },
            "a question in Chinese" to quiet.map { it.copy(status = AgentBotStatus.NeedsYou, ask = "先合并还是先发布？") }, // i18n-ignore: a bot's own words
            "a state" to quiet.map { it.copy(status = AgentBotStatus.Working) },
            "words in Japanese, no time" to quiet.map { it.copy(preview = "まとめました", activeAtMs = 0) }, // i18n-ignore: a bot's own words
            "nothing to say" to quiet.map { it.copy(preview = null) },
            "out of reach, its agent unknown" to quiet.map { it.copy(status = AgentBotStatus.Unavailable, agent = null) },
        )
        assertEquals(changes.mapValues { before }, changes.mapValues { (_, change) ->
            rule.runOnIdle { service.bots.value = change }
            rule.waitForIdle()
            place()
        })
    }

    /** The rows of the open chat that are lit, the bot's and its own in the list (the chosen filter is selected too). */
    private fun litRows() = rule.onAllNodes(isSelected() and SemanticsMatcher("is a row of the open chat") { node ->
        node.config.getOrNull(SemanticsProperties.ContentDescription).orEmpty().any { it.startsWith("Research bot, ") } ||
            node.config.getOrNull(SemanticsProperties.Text).orEmpty().any { it.text == "Compare the sources" }
    }).fetchSemanticsNodes().size

    private val sidebar = AgentsSidebarLayout(prefix = {}, footer = {}, waiting = emptyList(), onSearch = {}, searchPick = null, onSearchPicked = {})

    @Test fun inTheMergedSidebarOneRowIsLitTheOneItWasOpenedFrom() {
        show(sidebar = sidebar, twoPanes = true)
        fun lit() = rule.onNode(isSelected() and (hasContentDescription("Research bot, ", substring = true) or hasContentDescription("Garden, ", substring = true)))
        row("Research bot").performClick()
        rule.waitForIdle()
        lit().assertExists()
        assertEquals("the chat's own row is not lit too", 1, litRows())
        rule.onNodeWithText("Compare the sources").performClick()
        rule.waitForIdle()
        lit().assertDoesNotExist()
        assertEquals(1, litRows())
        // A chat the list has no row for is lit as its bot's, however it was opened.
        rule.runOnIdle { detail.value = ChatRoute("box", "chat-Garden") }
        rule.waitForIdle()
        lit().assertExists()
    }

    @Test fun besideTheListOneRowIsLitToo() {
        show(twoPanes = true)
        row("Research bot").performClick()
        rule.waitForIdle()
        assertEquals(1, litRows())
        rule.onNodeWithText("Compare the sources").performClick()
        rule.waitForIdle()
        assertEquals(1, litRows())
    }

    @Test fun botHomeChatAppearsOnceWhenShownAndCarriesBotMarkWhenHidden() {
        val botHome = Session(
            "laptop", "chat-Research bot", title = "Research Home", state = "needs_you",
            cwd = "/home/example/bots/research", repoRoot = "/home/example/bots/research", worktree = "/home/example/bots/research",
            lastText = "unique-bot-needle", bot = SessionBot("b-research", "Research bot", home = true),
        )
        val botNonHome = Session(
            "laptop", "side-bot", title = "Research Side", state = "working",
            cwd = "/home/example/site", repoRoot = "/home/example/site", worktree = "/home/example/site",
            bot = SessionBot("b-research", "Research bot", home = false),
        )
        val ordinary = Session(
            "laptop", "login", title = "Fix the login form", state = "working",
            cwd = "/home/example/site", repoRoot = "/home/example/site", worktree = "/home/example/site",
        )
        model = agentsModel(listOf(botHome, botNonHome, ordinary), listOf(Machine("laptop", "Laptop", online = true)), bots = service)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome, LocalUIPlacementState provides placement,
                    LocalDetailKey provides detail.value) {
                    Box(Modifier.width(400.dp)) { AgentsScreen(model, navigator, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC)) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        rule.waitForIdle()

        // Section shown: Research Home and its empty folder are absent, count excludes it, non-home bot chat stays with Bot mark.
        row("Research bot").assertIsDisplayed()
        rule.onNodeWithText("Research Home").assertDoesNotExist()
        rule.onNodeWithText("research").assertDoesNotExist()
        rule.onNodeWithText("2 sessions").assertIsDisplayed()
        rule.onNodeWithText("Research Side").assertIsDisplayed()
        assertEquals(1, rule.onAllNodesWithText("Bot").fetchSemanticsNodes().size)

        // Deep link / notification open of covered bot Home Chat lights ONLY the bot row even beside the separate Agents list.
        rule.runOnIdle { detail.value = ChatRoute("laptop", "chat-Research bot") }
        rule.waitForIdle()
        rule.onNode(isSelected() and hasContentDescription("Research bot, ", substring = true)).assertExists()

        // Search matching a word inside the bot's chat (not its name) keeps the chat reachable with its Bot mark.
        rule.runOnIdle { model.query("unique-bot-needle") }
        rule.waitForIdle()
        rule.onNodeWithText("Research Home").assertIsDisplayed()
        rule.onNodeWithText("Bot").assertIsDisplayed()

        // Section hidden: Research Home returns with a Bot mark spoken by TalkBack.
        rule.runOnIdle {
            model.query("")
            placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden)
        }
        rule.waitForIdle()
        rule.onNodeWithText("Bots").assertDoesNotExist()
        rule.onNodeWithText("3 sessions").assertIsDisplayed()
        rule.onNodeWithText("Research Home").assertIsDisplayed()
        val spokenRows = rule.onAllNodes(SemanticsMatcher("merged row speaks Research Home and Bot") { node ->
            val texts = node.config.getOrNull(SemanticsProperties.Text).orEmpty().map { it.text }
            "Research Home" in texts && "Bot" in texts
        }).fetchSemanticsNodes()
        assertTrue("TalkBack reads Bot on the merged row", spokenRows.isNotEmpty())
    }

    @Test fun botMarkShowsAcrossStylesAndRowLayouts() {
        placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden)
        val botHome = Session(
            "laptop", "chat-mybot", title = "Daily Bot", state = "working",
            cwd = "/home/example/site", repoRoot = "/home/example/site", worktree = "/home/example/site",
            bot = SessionBot("b-mybot", "Daily Bot", home = true),
        )
        val style = mutableStateOf(AppStyle.Glass)
        model = agentsModel(listOf(botHome), listOf(Machine("laptop", "Laptop", online = true)), bots = service)
        rule.setContent {
            PersonaTheme(style = style.value, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome, LocalUIPlacementState provides placement) {
                    Box(Modifier.width(400.dp)) { AgentsScreen(model, navigator, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC)) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        for (display in AgentListDisplay.entries) {
            rule.runOnIdle { style.value = AppStyle.Glass; model.display(display) }
            rule.waitForIdle()
            rule.onNodeWithText("Bot").assertIsDisplayed()
        }
        for (look in listOf(AppStyle.Brief, AppStyle.Board)) {
            rule.runOnIdle { style.value = look; model.display(AgentListDisplay.Avatar) }
            rule.waitForIdle()
            rule.onNodeWithText("Bot").assertIsDisplayed()
        }
    }
}
