package persona.feature.agents

import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import java.time.Duration
import java.time.Instant
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.FoldedAs
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.ListTapMotion
import persona.core.designsystem.ListTapMotionKind
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentQuickFilter
import persona.core.domain.sort.waitsForYou
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind

/** The Bots section on the Agents page (#41195): which bots it has, its fold, and that the list pays nothing for it. */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentsBotsTest {
    private val research = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2, ask = "Which one?")
    private val mine = bot("mybot", AgentBotStatus.Working)
    private val garden = bot("Garden", machine = "box", preview = "Watered")
    private val service = FakeBots(listOf(garden, research, mine))
    private val dependencies = agentsDependencies(
        listOf(Session("laptop", "login", title = "Fix the login form", state = "working"), Session("box", "importer", title = "Profile the importer", state = "working")),
        listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true, manager = "work"),
            Machine("laptop~g0a1b2c3d", "Laptop", online = true)))
    private val models = mutableListOf<AgentsViewModel>()

    @Before fun setMain() { Dispatchers.setMain(StandardTestDispatcher()) }
    @After fun tearDown() {
        models.forEach { it.viewModelScope.cancel() }
        Dispatchers.resetMain()
    }

    private fun TestScope.start(bots: AgentBots? = service, botsShown: Boolean = true): AgentsViewModel {
        val model = dependencies.let { AgentsViewModel(it.sessions(), it.interactions(), it.connection(), it.sender(), it.preferences(), botService = bots, initialBotsShown = botsShown) }
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()
        return model
    }
    private val AgentsViewModel.names: List<String>? get() = page.value.bots?.rows?.map { it.name }

    @Test fun theSectionFollowsTheListsOwnSearchAndFilters() = runTest {
        val model = start()
        fun after(change: () -> Unit): List<String>? { change(); runCurrent(); return model.names }
        assertEquals("what waits first, whatever order the hub sent", listOf("Research bot", "mybot", "Garden"), model.names)
        assertEquals(listOf("Research bot"), after { model.filter(AgentQuickFilter.NeedsYou) })
        assertNull("another quick filter leaves the section out", after { model.filter(AgentQuickFilter.Working) })
        assertEquals(listOf("Garden"), after { model.filter(AgentQuickFilter.All); model.machine("box") })
        assertEquals(listOf("mybot"), after { model.machine(""); model.query("MY") })
        assertTrue("a search it answers is not a search without results", model.page.value.botsAnswer)
        assertNull(after { model.query("nothing like it") })
        assertFalse(model.page.value.botsAnswer)
        assertNull("History lists what has ended", after { model.query(""); model.range(AgentRange.History) })
        assertEquals(3, after { model.range(AgentRange.Running) }?.size)
        assertNull("the console's running agents have no bots among them", after { model.setConsoleMode(AgentConsoleAgentsMode.Running) })
        assertEquals(3, after { model.setConsoleMode(AgentConsoleAgentsMode.External) }?.size)
    }

    @Test fun aSearchByTimeReadsTheClockOfToday() {
        val now = Instant.parse("2026-11-05T09:30:00Z")
        // The page keeps the settings of the day it was opened.
        val page = AgentsPageState(settings = AgentListSettings(query = "since:24h", now = now.minus(Duration.ofDays(9))))
        val bots = listOf(mine.copy(activeAtMs = now.minus(Duration.ofHours(2)).toEpochMilli()), garden.copy(activeAtMs = now.minus(Duration.ofDays(3)).toEpochMilli()))
        assertEquals(listOf("mybot"), page.withBots(bots, now = now).bots?.rows?.map { it.name })
    }

    @Test fun anotherAssistantsAndAnotherHubsBotsAreLeftOut() = runTest {
        val elsewhere = research.copy(machineId = "laptop~g0a1b2c3d")
        service.bots.value = listOf(garden, research, elsewhere)
        val model = start()
        val roster = ManagerRoster(listOf(HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
            HubManager("work", "Work", online = true)), "assistant")
        model.show(CurrentAssistant(roster))
        runCurrent()
        // The build server is the other assistant's; another hub's computers are no assistant's of this one.
        assertEquals(listOf("laptop", "laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
        model.show(CurrentAssistant(roster, AssistantManagerChoice.Choice(manager = "work", defaultId = "assistant")))
        runCurrent()
        assertEquals(listOf("laptop~g0a1b2c3d", "box"), model.page.value.bots?.rows?.map { it.machineId })
        model.group(GroupFilter("g0a1b2c3d"))
        runCurrent()
        assertEquals(listOf("laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
    }

    @Test fun aBotsChangeBuildsNoListAndAHubWithoutBotsChangesNothing() = runTest {
        val model = start()
        val before = model.page.value
        service.bots.value = listOf(mine.copy(status = AgentBotStatus.Paused))
        runCurrent()
        assertEquals(AgentBotStatus.Paused, model.page.value.bots?.rows?.single()?.status)
        assertSame(before.list, model.page.value.list)
        assertSame(before.sessions, model.page.value.sessions)
        service.bots.value = emptyList()
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(start(bots = null).page.value.list.groups, model.page.value.list.groups)
    }

    @Test fun theListNeverWaitsForTheBots() = runTest {
        val model = start(object : AgentBots {
            override val bots: Flow<List<AgentBot>> = flow { awaitCancellation() }
            override suspend fun follow() = awaitCancellation()
        })
        assertTrue(model.page.value.loaded)
        assertEquals(2, model.page.value.allCount)
        assertNull(model.page.value.bots)
    }

    @Test fun theFoldIsKeptOnThisPhoneInEveryGroupingAndAfterARelaunch() = runTest {
        val model = start()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.grouping(AgentGrouping.State)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        val next = start()
        assertTrue(next.page.value.bots!!.folded)
        next.foldBots()
        runCurrent()
        assertFalse(next.page.value.bots!!.folded)
        assertFalse(dependencies.preferences().botsFolded.first())
    }

    @Test fun aSearchOpensTheSectionAndForgetsWhatIsFoldedInIt() = runTest {
        val model = start()
        model.foldBots()
        model.query("bot")
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.query("mybot")
        runCurrent()
        assertFalse("another search shows what it finds", model.page.value.bots!!.folded)
        model.query("")
        runCurrent()
        assertTrue("the kept fold is back", model.page.value.bots!!.folded)
        assertTrue(dependencies.preferences().botsFolded.first())
    }

    @Test fun collapseAllAndExpandAllTakeTheSectionAlong() = runTest {
        val model = start()
        model.foldAll(true)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.foldAll(false)
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
    }

    @Test fun aFoldMovesTheListAsItsOwnFoldsDo() = runTest {
        val model = start()
        val motion = ListTapMotion()
        model.attachListTap(motion)
        val before = model.page.value.tapEpoch
        model.foldBots()
        assertEquals(ListTapMotionKind.State, motion.kind)
        runCurrent()
        assertEquals("the page of the tap says so, so the motion waits for it alone", before + 1, model.page.value.tapEpoch)
    }

    @Test fun theBotsAreFollowedWhileAskedAndReadAgainOnRefresh() = runTest {
        val model = start()
        assertEquals("the page alone asks the hub for nothing", 0, service.reads.get())
        val watching = launch { model.watchBots() }
        runCurrent()
        assertEquals(1 to 1, service.following.get() to service.reads.get())
        model.refresh()
        runCurrent()
        assertEquals(1 to 2, service.following.get() to service.reads.get())
        watching.cancelAndJoin()
        assertEquals(0, service.following.get())
    }

    @Test fun aTapOpensTheBotsChatOrSaysThatItHasNone() = runTest {
        val model = start()
        assertEquals(SessionKey("laptop", "chat-mybot"), model.openBot(mine, "Laptop"))
        assertNull(model.notice.value)
        val away = garden.copy(sessionId = null, machineName = "Build server")
        assertNull(model.openBot(away, null))
        assertEquals(AgentText(R.string.agents_bot_no_chat, "Garden", "Build server"), model.notice.value)
    }

    private val asks = research.copy(botId = "b-1", waiting = listOf(BotQuestion("q1", "side", "Paint", "Which color?"),
        BotQuestion("q2", "chat-Research bot", ask = "Which one?"), BotQuestion("q3", ask = "Proceed?")))

    /** Handled in Orca only (#51008): the row stays what it was, and a tap says so instead of opening anything. */
    @Test fun aBlockedBotStaysListedAndOpensNothing() = runTest {
        val model = start()
        val before = model.names
        val waiting = service.bots.value.count { it.waitsForYou }
        service.bots.value = service.bots.value.map { it.copy(waiting = listOf(BotQuestion("q1", "side", "Paint", "Which color?"))).inOrcaOnly() }
        runCurrent()
        assertEquals(before, model.names)
        val rows = requireNotNull(model.page.value.bots).rows
        assertEquals(waiting, rows.count { it.waitsForYou })
        val bot = rows.first()
        assertNull(model.openBot(bot, "Laptop"))
        assertEquals(AgentText(R.string.agents_bot_in_orca, bot.name), model.notice.value)
        assertNull(model.openQuestion(bot, bot.waiting.single()))
    }

    @Test fun aQuestionOpensTheChatThatAskedItAndIsTheOneLit() = runTest {
        service.bots.value = listOf(garden, asks, mine)
        val model = start()
        val chats = asks.waiting.map { model.openQuestion(asks, it) }
        assertEquals("one that cannot be opened never opens the main chat", listOf(SessionKey("laptop", "side"), SessionKey("laptop", "chat-Research bot"), null), chats)
        model.openQuestion(asks, asks.waiting.first())
        runCurrent()
        assertTrue(model.page.value.bots!!.lights(ChatRoute("laptop", "side")))
        // Answered: the question's row is gone, and the chat is lit in the list again.
        service.bots.value = listOf(garden, asks.copy(status = AgentBotStatus.Idle, needsYou = 0, waiting = emptyList()), mine)
        runCurrent()
        assertFalse(model.page.value.bots!!.lights(ChatRoute("laptop", "side")))
    }

    @Test fun aQuestionOpensTheExactPageOfItsChat() {
        val chat = SessionKey("laptop", "side")
        val open = BotQuestion("q1", "side")
        val plain = ChatRoute("laptop", "side", kind = ConversationKind.Agent)
        assertEquals(plain, questionRoute(chat, open, Session("laptop", "side")))
        val closed = open.copy(closed = true)
        assertEquals("its main chat's page would open instead", plain.copy(side = true), questionRoute(chat, closed, null))
        assertEquals(plain.copy(side = true), questionRoute(chat, open, Session("laptop", "side", foldedUnder = "home", foldedAs = FoldedAs.SIDE)))
    }

    @Test fun waitingBotsAreTheSameUnderEveryQuickFilter() = runTest {
        service.bots.value = listOf(garden, asks, mine)
        val model = start()
        for (filter in listOf(AgentQuickFilter.All, AgentQuickFilter.NeedsYou, AgentQuickFilter.Working, AgentQuickFilter.Unread)) {
            model.filter(filter); runCurrent()
            assertEquals(filter.name, listOf(asks), model.page.value.waitingBots)
        }
        model.filter(AgentQuickFilter.All); model.machine("box"); runCurrent()
        assertEquals(emptyList<AgentBot>(), model.page.value.waitingBots)
    }

    @Test fun aNewQuestionLandsInAHeldSection() {
        val held = feedPage(feedSession("a")).withBots(listOf(asks, mine))
        val more = asks.copy(needsYou = 3, waiting = asks.waiting + BotQuestion("q4", "other"))
        assertEquals(more, landCritical(held, feedPage(feedSession("a")).withBots(listOf(more, mine))).bots!!.rows.first())
        // A chat's name that the hub takes back does not wait for the finger either.
        val named = asks.copy(waiting = asks.waiting.map { it.copy(chatTitle = "Paint") })
        val unnamed = asks.copy(waiting = asks.waiting.map { it.copy(chatTitle = null) })
        val shown = feedPage(feedSession("a")).withBots(listOf(named, mine))
        assertEquals(unnamed, landCritical(shown, feedPage(feedSession("a")).withBots(listOf(unnamed, mine))).bots!!.rows.first())
    }

    @Test fun theRowAChatWasOpenedFromIsTheOneLit() = runTest {
        val model = start()
        val chat = ChatRoute("laptop", "chat-mybot")
        assertFalse("opened elsewhere, its own row in the list is", model.page.value.bots!!.lights(chat))
        model.openBot(mine, "Laptop")
        runCurrent()
        assertTrue(model.page.value.bots!!.lights(chat))
        assertFalse(model.page.value.bots!!.lights(ChatRoute("laptop", "login")))
        assertFalse("a folded section has no row to light", model.page.value.bots!!.copy(folded = true).lights(chat))
        model.opened(model.page.value.list.groups.flatMap { it.rows }.first())
        runCurrent()
        assertFalse(model.page.value.bots!!.lights(chat))
    }

    /** While the list holds still under a scroll (AgentsFeed.kt), what needs the user lands and the rest waits in its place. */
    @Test fun whatNeedsTheUserLandsInAHeldSection() {
        val held = feedPage(feedSession("a")).withBots(listOf(garden, mine, research))
        val latest = feedPage(feedSession("a")).withBots(listOf(
            mine.copy(status = AgentBotStatus.NeedsYou, needsYou = 1), research.copy(status = AgentBotStatus.Idle, needsYou = 0), garden.copy(preview = "Watered again")))
        val landed = landCritical(held, latest).bots!!
        assertEquals("nothing moves under the finger", listOf("Research bot", "mybot", "Garden"), landed.rows.map { it.name })
        assertEquals(listOf(AgentBotStatus.Idle, AgentBotStatus.NeedsYou, AgentBotStatus.Idle), landed.rows.map { it.status })
        assertEquals("Watered", landed.rows.last().preview)
        val words = feedPage(feedSession("a")).withBots(listOf(garden.copy(preview = "Watered again"), mine, research))
        assertSame("nothing of the kind changed: the page itself", held, landCritical(held, words))
    }

    @Test fun coveredBotHomeChatsAreLeftOutEverywhereWhenShownAndReturnWhenHidden() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working", cwd = "/home/example/bots/mybot",
            repoRoot = "/home/example/bots/mybot", worktree = "/home/example/bots/mybot", paneId = "herdr:1:1",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val botAsk = Session("box", "chat-Garden", title = "Garden", state = "needs_you", cwd = "/home/example/bots/garden",
            repoRoot = "/home/example/bots/garden", worktree = "/home/example/bots/garden", bot = SessionBot("b-garden", "Garden", home = true))
        val botNonHome = Session("laptop", "chat-side", title = "Bot side chat", state = "unread", cwd = "/home/example/site",
            repoRoot = "/home/example/site", worktree = "/home/example/site", bot = SessionBot("b-mybot", "mybot", home = false))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working", cwd = "/home/example/site",
            repoRoot = "/home/example/site", worktree = "/home/example/site")
        val botsService = FakeBots(listOf(mine, garden.copy(status = AgentBotStatus.NeedsYou, needsYou = 1, ask = "Water now?")))
        val deps = agentsDependencies(
            listOf(botHome, botAsk, botNonHome, ordinary),
            listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true)),
            pins = listOf(botHome.key.path),
        )
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()

        val shownPage = model.page.value
        val shownIds = shownPage.list.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertEquals(listOf("Garden", "mybot"), shownPage.bots?.rows?.map { it.name })
        assertFalse(botHome.key.path in shownIds)
        assertFalse(botAsk.key.path in shownIds)
        assertTrue(botNonHome.key.path in shownIds)
        assertTrue(ordinary.key.path in shownIds)
        assertEquals(2, shownPage.allCount)
        assertEquals(2, shownPage.machineTotal)
        assertEquals(mapOf("laptop" to 2, "box" to 0), shownPage.machineCounts.associate { it.machine.id to it.count })
        assertFalse("empty computer box omitted", shownPage.list.machines.any { it.machine.id == "box" })
        assertEquals(1, shownPage.list.counts[AgentQuickFilter.Working])
        assertEquals(0, shownPage.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(1, shownPage.list.counts[AgentQuickFilter.Unread])
        assertTrue("cardless waiting row for covered bot omitted",
            agentNeedsYouRows(emptyList(), shownPage.sessions, shownPage.settings) { false }.isEmpty())

        // Tapping Working keeps the bot's Home Chat out.
        model.filter(AgentQuickFilter.Working)
        runCurrent()
        assertEquals(setOf(ordinary.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id }.toSet())

        // Recently Used omits covered bot Home Chats too.
        model.filter(AgentQuickFilter.All)
        model.grouping(AgentGrouping.Recent)
        runCurrent()
        assertEquals(setOf(botNonHome.key.path, ordinary.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id }.toSet())

        // History range and Console Running have no Bots section, so bot Home Chats are not left out there.
        model.setConsoleMode(AgentConsoleAgentsMode.Running)
        runCurrent()
        assertNull(model.page.value.bots)
        assertTrue(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })
        model.setConsoleMode(null)
        runCurrent()
        // History lists ended sessions with no Bots section.
        model.range(AgentRange.History)
        runCurrent()
        assertNull(model.page.value.bots)
        model.range(AgentRange.Running)
        runCurrent()

        // Hiding the Bots section returns every bot Home Chat and its counts.
        model.setBotsShown(false)
        runCurrent()
        val hiddenPage = model.page.value
        assertNull(hiddenPage.bots)
        val hiddenIds = hiddenPage.list.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertTrue(botHome.key.path in hiddenIds)
        assertTrue(botAsk.key.path in hiddenIds)
        assertEquals(4, hiddenPage.allCount)
        assertEquals(mapOf("laptop" to 3, "box" to 1), hiddenPage.machineCounts.associate { it.machine.id to it.count })
        assertEquals(2, hiddenPage.list.counts[AgentQuickFilter.Working])
        assertEquals(1, hiddenPage.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(1, agentNeedsYouRows(emptyList(), hiddenPage.sessions, hiddenPage.settings) { false }.size)
    }

    @Test fun botHomeChatStaysReachableUntilBotsLoadAndMovesAtomicallyWithoutDuplicates() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working", lastText = "unique-needle",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working")
        val botsService = FakeBots(emptyList())
        val deps = agentsDependencies(listOf(botHome, ordinary), listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        val emitted = mutableListOf<AgentsPageState>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect { if (it.loaded) emitted += it } }
        runCurrent()

        // Before bots load: no Bots section, Home Chat stays reachable in sessions list.
        assertNull(model.page.value.bots)
        assertTrue(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })

        // Once bots arrive: moves atomically from sessions list to Bots section.
        botsService.bots.value = listOf(mine)
        runCurrent()
        assertEquals(listOf("mybot"), model.page.value.bots?.rows?.map { it.name })
        assertFalse(botHome.key.path in model.page.value.list.groups.flatMap { it.rows }.map { it.id })

        // A display-only update on the bot still builds no new list.
        val beforeUpdate = model.page.value
        botsService.bots.value = listOf(mine.copy(preview = "Updated preview", status = AgentBotStatus.Idle))
        runCurrent()
        assertSame(beforeUpdate.list, model.page.value.list)

        // Toggle hidden and back: no emission ever duplicates or drops the bot's chat.
        model.setBotsShown(false)
        runCurrent()
        model.setBotsShown(true)
        runCurrent()

        assertTrue(emitted.isNotEmpty())
        for (snapshot in emitted) {
            val inBots = snapshot.bots?.rows.orEmpty().any { it.chat == botHome.key }
            val inList = snapshot.list.groups.flatMap { it.rows }.any { it.session.key == botHome.key }
            assertTrue("every emission places botHome in exactly one place (inBots=$inBots, inList=$inList)", inBots xor inList)
        }

        // A search that matches the chat's text (not the bot's name) hides the bot row and keeps the chat in search results.
        model.query("unique-needle")
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(listOf(botHome.key.path), model.page.value.list.groups.flatMap { it.rows }.map { it.id })
    }

    @Test fun coldStartWaitsForDiskRestoreBeforePaintingSoBotHomeDoesNotFlicker() = runTest {
        val botHome = Session("laptop", "chat-mybot", title = "mybot", state = "working",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val ordinary = Session("laptop", "login", title = "Fix login", state = "working")
        val botsService = FakeBots(emptyList(), initialRestored = false)
        val sessionsRepo = object : persona.core.contracts.api.SessionsRepository {
            override val machines = kotlinx.coroutines.flow.MutableStateFlow(listOf(Machine("laptop", "Laptop", online = true)))
            override val sessions = kotlinx.coroutines.flow.MutableStateFlow(listOf(botHome, ordinary))
            override val listStatus = kotlinx.coroutines.flow.MutableStateFlow(persona.core.contracts.api.SessionListStatus(loaded = false))
            override suspend fun refresh() = Unit
        }
        val deps = agentsDependencies(listOf(botHome, ordinary), listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(sessionsRepo, deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        val emitted = mutableListOf<AgentsPageState>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect { emitted += it } }
        runCurrent()

        // While bots disk snapshot is restoring and network has not loaded yet, do not flash botHome in sessions list.
        assertTrue(emitted.none { it.list.groups.flatMap { g -> g.rows }.any { row -> row.session.key == botHome.key } })

        // Once disk restore finishes with cached bots and network marks loaded, botHome appears only in Bots.
        botsService.bots.value = listOf(mine)
        botsService.restored.value = true
        sessionsRepo.listStatus.value = persona.core.contracts.api.SessionListStatus(loaded = true)
        runCurrent()

        assertTrue(model.page.value.loaded)
        assertEquals(listOf("mybot"), model.page.value.bots?.rows?.map { it.name })
        assertTrue(emitted.none { it.list.groups.flatMap { g -> g.rows }.any { row -> row.session.key == botHome.key } })
    }

    @Test fun quickFilterCountsStayEqualAcrossEveryFilterWithWaitingWorkingAndIdleBots() = runTest {
        val waitingBot = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 1, ask = "Approve?")
        val workingBot = bot("mybot", AgentBotStatus.Working)
        val idleBot = bot("Release bot", AgentBotStatus.Idle, preview = "All caught up")
        val waitingHome = Session(
            "laptop", "chat-Research bot", title = "Research bot", state = "needs_you", paneId = "herdr:1:1",
            cwd = "/home/example/bots/research", repoRoot = "/home/example/bots/research", worktree = "/home/example/bots/research",
            bot = SessionBot("b-research", "Research bot", home = true),
        )
        val workingHome = Session(
            "laptop", "chat-mybot", title = "mybot", state = "working", paneId = "herdr:1:2",
            cwd = "/home/example/bots/mybot", repoRoot = "/home/example/bots/mybot", worktree = "/home/example/bots/mybot",
            bot = SessionBot("b-mybot", "mybot", home = true),
        )
        val idleHome = Session(
            "laptop", "chat-Release bot", title = "Release bot", state = "idle",
            cwd = "/home/example/bots/release", repoRoot = "/home/example/bots/release", worktree = "/home/example/bots/release",
            bot = SessionBot("b-release", "Release bot", home = true),
        )
        val uncoveredBotHome = Session(
            "laptop", "chat-Ghost", title = "Ghost", state = "working",
            cwd = "/home/example/bots/ghost", repoRoot = "/home/example/bots/ghost", worktree = "/home/example/bots/ghost",
            bot = SessionBot("b-ghost", "Ghost", home = true),
        )
        val ordinaryWaiting = Session("laptop", "ask-1", title = "Approve deploy", state = "needs_you", cwd = "/home/example/site")
        val ordinaryWorking = Session("laptop", "work-1", title = "Fix login", state = "working", paneId = "herdr:1:3", cwd = "/home/example/site")
        val ordinaryBg = Session("laptop", "bg-1", title = "Watch build", state = "working", backgroundWaiting = true, cwd = "/home/example/site")
        val ordinaryUnread = Session("laptop", "done-1", title = "Finished tests", state = "unread", cwd = "/home/example/site")
        val ordinaryFeishu = Session("laptop", "lark-1", title = "Team chat", state = "idle", paneId = "botmux:1", spaceKind = "botmux", cwd = "/home/example/site")
        val allSessions = listOf(waitingHome, workingHome, idleHome, uncoveredBotHome, ordinaryWaiting, ordinaryWorking, ordinaryBg, ordinaryUnread, ordinaryFeishu)
        val botsService = FakeBots(listOf(waitingBot, workingBot, idleBot))
        val deps = agentsDependencies(allSessions, listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = botsService, initialBotsShown = true)
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()

        val expectedCounts = mapOf(
            AgentQuickFilter.NeedsYou to 1,
            AgentQuickFilter.Unread to 1,
            AgentQuickFilter.Working to 2, // ordinaryWorking + uncoveredBotHome; excludes covered workingHome
            AgentQuickFilter.BackgroundWaiting to 1,
            AgentQuickFilter.Feishu to 1,
            AgentQuickFilter.Terminal to 1, // ordinaryWorking only; excludes covered waitingHome & workingHome
        )
        for (grouping in listOf(AgentGrouping.Repo, AgentGrouping.Recent)) {
            model.grouping(grouping)
            runCurrent()
            for (filter in AgentQuickFilter.entries) {
                model.filter(filter)
                runCurrent()
                val page = model.page.value
                assertEquals("${grouping.name}/${filter.name}: counts stay equal", expectedCounts, page.list.counts)
                assertEquals("${grouping.name}/${filter.name}: allCount stays equal", 6, page.allCount)
                val drawnIds = page.list.groups.flatMap { it.rows }.map { it.id }.toSet()
                if (filter == AgentQuickFilter.Working) {
                    assertTrue("uncovered bot stays in Working list", uncoveredBotHome.key.path in drawnIds)
                    assertFalse("covered working bot stays out of Working list", workingHome.key.path in drawnIds)
                }
            }
        }
        // Range All keeps the same filter-independent counts when an offline bot Home Chat sits in history.
        val offlineIdleBot = bot("Offline bot", AgentBotStatus.Idle)
        val offlineBotHome = Session("laptop", "chat-Offline bot", title = "Offline bot", state = "offline", status = "stopped", paneId = "herdr:1:9",
            cwd = "/home/example/bots/offline", bot = SessionBot("b-offline", "Offline bot", home = true))
        val offlineDeps = agentsDependencies(allSessions + offlineBotHome, listOf(Machine("laptop", "Laptop", online = true)))
        val offlineModel = AgentsViewModel(offlineDeps.sessions(), offlineDeps.interactions(), offlineDeps.connection(), offlineDeps.sender(), offlineDeps.preferences(),
            botService = FakeBots(listOf(waitingBot, workingBot, idleBot, offlineIdleBot)), initialBotsShown = true)
        models += offlineModel
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { offlineModel.page.collect {} }
        runCurrent()
        offlineModel.range(AgentRange.All)
        runCurrent()
        val rangeAllCounts = offlineModel.page.value.list.counts
        assertEquals("offline covered bot Home Chat excluded from Terminal count under All", 1, rangeAllCounts[AgentQuickFilter.Terminal])
        offlineModel.filter(AgentQuickFilter.NeedsYou)
        runCurrent()
        assertEquals("range All counts stay equal under NeedsYou", rangeAllCounts, offlineModel.page.value.list.counts)
    }

    @Test fun pagedCountsAndMachineCountsStayEqualAcrossQuickFiltersWithBots() = runTest {
        val waitingBot = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 1, ask = "Approve?")
        val workingBot = bot("mybot", AgentBotStatus.Working)
        val idleBot = bot("Release bot", AgentBotStatus.Idle)
        val boxBot = bot("Garden", AgentBotStatus.Working, machine = "box")
        val waitingHome = Session("laptop", "chat-Research bot", title = "Research bot", state = "needs_you", paneId = "herdr:1:1",
            cwd = "/home/example/bots/research", repoRoot = "/home/example/bots/research", spaceId = "sp-bot",
            bot = SessionBot("b-research", "Research bot", home = true))
        val workingHome = Session("laptop", "chat-mybot", title = "mybot", state = "working", paneId = "herdr:1:2",
            cwd = "/home/example/bots/mybot", repoRoot = "/home/example/bots/mybot", spaceId = "sp-bot", lastText = "unique-needle",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val idleHome = Session("laptop", "chat-Release bot", title = "Release bot", state = "idle",
            cwd = "/home/example/site", repoRoot = "/home/example/site", spaceId = "sp-bot",
            bot = SessionBot("b-release", "Release bot", home = true))
        val boxHome = Session("box", "chat-Garden", title = "Garden", state = "working",
            cwd = "/home/example/bots/garden", repoRoot = "/home/example/bots/garden", spaceId = "sp-garden",
            bot = SessionBot("b-garden", "Garden", home = true))
        val ordinaryWorking = Session("laptop", "work-1", title = "Fix login", state = "working", paneId = "herdr:1:3",
            cwd = "/home/example/site", repoRoot = "/home/example/site", spaceId = "sp-site")
        val ordinaryWaiting = Session("laptop", "ask-1", title = "Approve deploy", state = "needs_you",
            cwd = "/home/example/site", repoRoot = "/home/example/site", spaceId = "sp-site")
        val ordinaryBg = Session("laptop", "bg-1", title = "Watch build", state = "working", backgroundWaiting = true,
            cwd = "/home/example/site", repoRoot = "/home/example/site", spaceId = "sp-site")
        val ordinaryUnread = Session("laptop", "done-1", title = "Tests done", state = "unread",
            cwd = "/home/example/site", repoRoot = "/home/example/site", spaceId = "sp-site")
        val ordinaryBox = Session("box", "box-1", title = "Sync assets", state = "idle",
            cwd = "/home/example/assets", repoRoot = "/home/example/assets", spaceId = "sp-assets")
        val allHubRows = listOf(ordinaryWorking, ordinaryWaiting, waitingHome, workingHome, idleHome, boxHome, ordinaryBg, ordinaryUnread, ordinaryBox)
        val allMachines = listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true))

        fun paneSourceOf(s: Session): String = when {
            s.paneId.isNullOrEmpty() -> "unknown"
            s.paneId!!.startsWith("botmux:") -> "feishu"
            else -> "terminal"
        }
        fun matchesQuery(s: Session, q: String): Boolean =
            q.isEmpty() || listOfNotNull(s.title, s.cwd, s.lastText).any { it.contains(q, ignoreCase = true) }
        fun countRows(rows: List<Session>, includeBotHomes: Boolean, revision: String = "rev-1"): persona.core.contracts.api.SessionListCounts {
            fun raw(items: List<Session>, rev: String): persona.core.contracts.api.SessionListCounts =
                persona.core.contracts.api.SessionListCounts(
                    total = items.size,
                    machine = items.groupingBy { it.machineId }.eachCount(),
                    project = items.groupingBy { it.repoRoot ?: it.cwd.orEmpty() }.eachCount(),
                    group = items.groupingBy { it.spaceId.orEmpty() }.eachCount(),
                    state = items.groupingBy { it.state.orEmpty() }.eachCount(),
                    paneSource = items.groupingBy(::paneSourceOf).eachCount(),
                    backgroundWaiting = items.count { it.state == "working" && it.backgroundWaiting },
                    revision = rev,
                )
            val base = raw(rows, revision)
            if (!includeBotHomes) return base
            val homes = rows.filter { it.bot?.home == true }
            return if (homes.isEmpty()) base else base.copy(botHomes = raw(homes, ""))
        }

        fun makePagedRepo(includeBotHomes: Boolean): persona.core.contracts.api.SessionsRepository {
            val loadedRows = kotlinx.coroutines.flow.MutableStateFlow(listOf(ordinaryWorking, ordinaryWaiting))
            val initialCounts = countRows(allHubRows, includeBotHomes)
            val status = kotlinx.coroutines.flow.MutableStateFlow(
                persona.core.contracts.api.SessionListStatus(paged = true, loaded = true, hasMore = true, total = allHubRows.size,
                    counts = initialCounts, machineCounts = initialCounts),
            )
            return object : persona.core.contracts.api.SessionsRepository {
                override val machines = kotlinx.coroutines.flow.MutableStateFlow(allMachines)
                override val sessions = loadedRows
                override val listStatus = status
                override suspend fun refresh() = Unit
                override suspend fun setListFilter(filter: persona.core.contracts.api.SessionListFilter) {
                    val scoped = allHubRows.filter { s ->
                        (filter.machineId == null || s.machineId == filter.machineId) && matchesQuery(s, filter.query)
                    }
                    val acrossMachines = allHubRows.filter { s -> matchesQuery(s, filter.query) }
                    val pageRows = scoped.filter { s -> filter.state == null || s.state == filter.state }
                    // Simulate a partial loaded window containing only the selected state's rows (never every bot Home Chat).
                    loadedRows.value = pageRows.take(2)
                    status.value = persona.core.contracts.api.SessionListStatus(
                        paged = true, loaded = true, hasMore = pageRows.size > 2, total = pageRows.size,
                        counts = countRows(scoped, includeBotHomes),
                        machineCounts = countRows(acrossMachines, includeBotHomes),
                        filter = filter,
                    )
                }
                override suspend fun listCounts(filter: persona.core.contracts.api.SessionListFilter): persona.core.contracts.api.SessionListCounts {
                    val matching = allHubRows.filter { s ->
                        (filter.machineId == null || s.machineId == filter.machineId) &&
                            (filter.project == null || (s.repoRoot ?: s.cwd) == filter.project) &&
                            (filter.group == null || s.spaceId == filter.group) &&
                            (filter.state == null || s.state == filter.state) &&
                            matchesQuery(s, filter.query)
                    }
                    return countRows(matching, includeBotHomes)
                }
            }
        }

        val repo = makePagedRepo(includeBotHomes = true)
        val deps = agentsDependencies(allHubRows, allMachines)
        val model = AgentsViewModel(repo, deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = FakeBots(listOf(waitingBot, workingBot, idleBot, boxBot)), initialBotsShown = true)
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()

        val onAll = model.page.value
        assertEquals(5, onAll.allCount)
        assertEquals(1, onAll.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(1, onAll.list.counts[AgentQuickFilter.Working])
        assertEquals(1, onAll.list.counts[AgentQuickFilter.BackgroundWaiting])
        assertEquals(1, onAll.list.counts[AgentQuickFilter.Unread])
        assertEquals(1, onAll.list.counts[AgentQuickFilter.Terminal])
        assertEquals(0, onAll.list.counts[AgentQuickFilter.Feishu])
        assertEquals(5, onAll.machineTotal)
        assertEquals(mapOf("laptop" to 4, "box" to 1), onAll.machineCounts.associate { it.machine.id to it.count })
        assertEquals(mapOf(null to 5), onAll.groupCounts)

        // Switching across every quick filter reloads a different partial page from the hub; every number stays identical.
        for (filter in AgentQuickFilter.entries) {
            model.filter(filter)
            runCurrent()
            val page = model.page.value
            assertEquals("${filter.name}: paged counts stay equal", onAll.list.counts, page.list.counts)
            assertEquals("${filter.name}: paged allCount stays equal", onAll.allCount, page.allCount)
            assertEquals("${filter.name}: paged machineTotal stays equal", onAll.machineTotal, page.machineTotal)
            assertEquals("${filter.name}: paged machineCounts stay equal", onAll.machineCounts, page.machineCounts)
            assertEquals("${filter.name}: paged groupCounts stay equal", onAll.groupCounts, page.groupCounts)
        }

        // Per-group and per-machine hub counts subtract bot_homes (and exclude bot-only folders/spaces from repoCount/spaceCount).
        model.filter(AgentQuickFilter.All)
        model.grouping(AgentGrouping.Repo)
        runCurrent()
        val siteGroup = model.page.value.list.groups.first { group -> group.rows.any { it.session.repoRoot == "/home/example/site" } }
        model.countGroup(siteGroup)
        runCurrent()
        val countedSite = model.page.value.list.groups.first { it.id == siteGroup.id }
        assertEquals(4, countedSite.totalCount)
        assertEquals(0, countedSite.stateCounts?.get(persona.core.contracts.AgentState.Idle))

        val laptopGroup = model.page.value.list.machines.first { it.machine.id == "laptop" }
        model.countMachine(laptopGroup)
        runCurrent()
        val countedLaptop = model.page.value.list.machines.first { it.machine.id == "laptop" }
        assertEquals(4, countedLaptop.sessionCount)
        assertEquals(1, countedLaptop.repoCount)
        assertEquals(1, countedLaptop.spaceCount)

        // Computer filter: box's bot Home Chat is subtracted on box; machine chips stay stable across all computers.
        model.machine("box")
        runCurrent()
        assertEquals(1, model.page.value.allCount)
        assertEquals(mapOf("laptop" to 4, "box" to 1), model.page.value.machineCounts.associate { it.machine.id to it.count })

        // Name search that leaves every bot out of the Bots section: matching bot Home Chat stays counted.
        model.machine("")
        model.query("unique-needle")
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(1, model.page.value.allCount)
        assertEquals(1, model.page.value.list.counts[AgentQuickFilter.Working])
        assertEquals(1, model.page.value.machineTotal)
        assertEquals(mapOf("laptop" to 1, "box" to 0), model.page.value.machineCounts.associate { it.machine.id to it.count })

        // Hiding the Bots section restores every bot Home Chat in every count.
        model.query("")
        model.setBotsShown(false)
        runCurrent()
        assertEquals(9, model.page.value.allCount)
        assertEquals(2, model.page.value.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(3, model.page.value.list.counts[AgentQuickFilter.Working])
        assertEquals(3, model.page.value.list.counts[AgentQuickFilter.Terminal])
        assertEquals(9, model.page.value.machineTotal)
        assertEquals(mapOf("laptop" to 7, "box" to 2), model.page.value.machineCounts.associate { it.machine.id to it.count })

        // Hub without bot_homes: numbers stay the hub's numbers across every filter (no loaded-page scanning).
        val legacyRepo = makePagedRepo(includeBotHomes = false)
        val legacyModel = AgentsViewModel(legacyRepo, deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = FakeBots(listOf(waitingBot, workingBot, idleBot, boxBot)), initialBotsShown = true)
        models += legacyModel
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { legacyModel.page.collect {} }
        runCurrent()
        val legacyAll = legacyModel.page.value
        assertEquals(9, legacyAll.allCount)
        assertEquals(2, legacyAll.list.counts[AgentQuickFilter.NeedsYou])
        assertEquals(3, legacyAll.list.counts[AgentQuickFilter.Working])
        legacyModel.filter(AgentQuickFilter.NeedsYou)
        runCurrent()
        assertEquals(legacyAll.list.counts, legacyModel.page.value.list.counts)
        assertEquals(legacyAll.allCount, legacyModel.page.value.allCount)
    }

    @Test fun needsYouRowsAndSidebarExclusionStayEqualAcrossFiltersWhenNonWaitingBotHasPendingCard() = runTest {
        val waitingBot = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 1, ask = "Approve?")
        val workingBot = bot("mybot", AgentBotStatus.Working)
        val waitingHome = Session("laptop", "chat-Research bot", title = "Research bot", state = "needs_you",
            bot = SessionBot("b-research", "Research bot", home = true))
        val workingHomeWithCard = Session("laptop", "chat-mybot", title = "mybot", state = "needs_you",
            bot = SessionBot("b-mybot", "mybot", home = true))
        val ordinaryWaiting = Session("laptop", "ask-1", title = "Approve deploy", state = "needs_you")
        val card = persona.core.contracts.Interaction(id = "ix-1", machineId = "laptop", sessionId = "chat-mybot", kind = "permission")
        val deps = agentsDependencies(listOf(waitingHome, workingHomeWithCard, ordinaryWaiting), listOf(Machine("laptop", "Laptop", online = true)))
        val model = AgentsViewModel(deps.sessions(), deps.interactions(), deps.connection(), deps.sender(), deps.preferences(),
            botService = FakeBots(listOf(waitingBot, workingBot)), initialBotsShown = true)
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()

        val allPage = model.page.value
        val allNeedsYou = agentNeedsYouRows(listOf(card), allPage.sessions, allPage.settings.copy(quick = AgentQuickFilter.All, query = "")) { false }
        assertEquals(listOf("agent:laptop/ask-1"), allNeedsYou.map { it.id })

        model.filter(AgentQuickFilter.NeedsYou)
        runCurrent()
        val needsYouPage = model.page.value
        assertEquals("quick filter counts stay identical", allPage.list.counts, needsYouPage.list.counts)
        val needsYouRowsUnderFilter = agentNeedsYouRows(listOf(card), needsYouPage.sessions, needsYouPage.settings.copy(quick = AgentQuickFilter.All, query = "")) { false }
        assertEquals("Needs you section rows stay identical under NeedsYou filter", allNeedsYou.map { it.id }, needsYouRowsUnderFilter.map { it.id })
        // Drawn rows under NeedsYou stay as #42107 made them: workingBot has no row in Bots under NeedsYou, so its chat stays reachable in the list.
        val drawnIds = needsYouPage.list.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertTrue("non-waiting bot Home Chat stays drawn under NeedsYou", workingHomeWithCard.key.path in drawnIds)
        assertFalse("waiting bot Home Chat stays omitted under NeedsYou", waitingHome.key.path in drawnIds)
    }
}
