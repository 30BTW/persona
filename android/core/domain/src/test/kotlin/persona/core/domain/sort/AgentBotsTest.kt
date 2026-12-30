package persona.core.domain.sort

import java.time.Instant
import kotlin.random.Random
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Direction
import persona.core.contracts.DirectionAgent
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTree
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.SessionListCounts
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView

/** The Bots section's rows and words (#41195), the same rules as the web's and iOS's. */
class AgentBotsTest {
    private val now = Instant.parse("2026-11-05T09:30:00Z")
    private fun bot(name: String, status: AgentBotStatus = AgentBotStatus.Idle, machine: String = "studio", needsYou: Int = 0, activeAt: Instant? = now) =
        AgentBot(id = "bot_$name:endpoint", name = name, machineId = machine, sessionId = "chat-$name", agent = "claude", status = status,
            needsYou = needsYou, activeAtMs = activeAt?.toEpochMilli() ?: 0)

    private val asking = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2)
    private val working = bot("mybot", AgentBotStatus.Working)
    private val paused = bot("晨报机器人", AgentBotStatus.Paused, machine = "laptop", needsYou = 1) // i18n-ignore: a bot's own name
    private val idle = bot("Release bot", activeAt = now.minusSeconds(3 * 86_400))
    private val away = bot("Old bot", AgentBotStatus.Unavailable, machine = "laptop")
    private val all = listOf(idle, asking, away, working, paused)

    private fun rows(settings: AgentListSettings = AgentListSettings(now = now)) = agentBotRows(all, settings) { if (it == "studio") "Mac Studio" else null }

    @Test fun theSecondLineFollowsTheHubsState() {
        val words = idle.copy(ask = "Which one?", preview = "Done with the notes.", purpose = "Writes release notes")
        fun line(status: AgentBotStatus) = words.copy(status = status).line
        assertEquals(AgentBotLine.Words("Which one?"), line(AgentBotStatus.NeedsYou))
        assertEquals(AgentBotLine.State(AgentBotStatus.Working), line(AgentBotStatus.Working))
        assertEquals(AgentBotLine.State(AgentBotStatus.Paused), line(AgentBotStatus.Paused))
        assertEquals(AgentBotLine.State(AgentBotStatus.Unavailable), line(AgentBotStatus.Unavailable))
        assertEquals(AgentBotLine.Words("Done with the notes."), line(AgentBotStatus.Idle))
        // What is missing gives way: the question to the state's words, the newest words to what it is for, then to nothing.
        assertEquals(AgentBotLine.State(AgentBotStatus.NeedsYou), words.copy(status = AgentBotStatus.NeedsYou, ask = null).line)
        assertEquals(AgentBotLine.Words("Writes release notes"), words.copy(preview = null).line)
        assertNull(words.copy(preview = null, purpose = null).line)
    }

    @Test fun theOrderIsTheSameHoweverTheHubListsThem() {
        val expected = listOf(asking, paused, away, working, idle)
        repeat(50) { assertEquals("a restart changes nothing", expected, agentBotRows(all.shuffled(Random(it)), AgentListSettings(now = now))) }
        // A pin comes next, inside each half; it never lifts a bot over one that waits.
        val pinned = idle.copy(pinned = true)
        assertEquals(listOf(asking, paused, pinned, away, working), agentBotRows(all - idle + pinned, AgentListSettings(now = now)))
        assertEquals(listOf(paused.copy(pinned = true), asking), agentBotRows(listOf(asking, paused.copy(pinned = true)), AgentListSettings(now = now)))
        // It goes back to its place once it was answered.
        val answered = asking.copy(status = AgentBotStatus.Idle, needsYou = 0)
        assertEquals(listOf(paused, away, answered, working, idle), agentBotRows(all - asking + answered, AgentListSettings(now = now)))
        // Two hubs may name a bot alike: its computer settles it.
        val twins = listOf("studio", "laptop").map { bot("Twin", machine = it) }
        assertEquals(twins.reversed(), agentBotRows(twins, AgentListSettings(now = now)))
    }

    private val sideQuestion = BotQuestion("q1", sessionId = "side", chatTitle = "Paint", ask = "Choose a color?")

    @Test fun whatWaitsIsTheHubsWordAndNeverWhatIsUnread() {
        val named = asking.copy(botId = "b-1", waiting = listOf(sideQuestion))
        assertEquals("its questions are said on their own lines", AgentBotLine.State(AgentBotStatus.NeedsYou), named.copy(ask = "Choose a color?").line)
        assertEquals(listOf(sideQuestion), named.questions)
        assertEquals(SessionKey("studio", "side"), named.chatOf(sideQuestion))
        assertNull("never its main chat instead", named.chatOf(sideQuestion.copy(sessionId = null)))
        // A blocked approval has no item, and a bot out of reach asks nothing now.
        assertTrue(named.copy(needsYou = 0, waiting = emptyList()).waitsForYou)
        val away = named.copy(status = AgentBotStatus.Unavailable)
        assertFalse(away.waitsForYou)
        assertEquals(emptyList<BotQuestion>(), away.questions)
    }

    @Test fun theFilterCountsEachWaitingChatOnce() {
        val main = asking.copy(botId = "b-1")
        val side = bot("Painter", AgentBotStatus.NeedsYou).copy(botId = "b-2", waiting = listOf(sideQuestion))
        val approval = bot("Installer", AgentBotStatus.NeedsYou).copy(botId = "b-3")
        val rows = setOf(SessionKey("studio", "side"), SessionKey("studio", "installing"))
        val sessions = listOf(Session("studio", "installing", bot = SessionBot("b-3", "Installer"))).associateBy { it.key }
        assertEquals("only the main chat has no row of its own", 1, waitingBotsBeside(listOf(main, side, approval), rows, sessions))
        assertEquals(3, waitingBotsBeside(listOf(main, side, approval), emptySet(), sessions))
        assertEquals("another computer's bot of the same id is another bot", 1,
            waitingBotsBeside(listOf(approval.copy(machineId = "laptop")), rows, sessions))
        // Its main chat asks beside its side chat: the row of the one does not stand for the other.
        val both = side.copy(waiting = listOf(sideQuestion, sideQuestion.copy(id = "q2"), BotQuestion("q3", sessionId = "home")))
        assertEquals(1, waitingBotsBeside(listOf(both), rows, sessions))
        assertEquals("a chat that asks twice is one", 2, waitingBotsBeside(listOf(both), emptySet(), sessions))
    }

    private val home = Session("studio", "home", state = "needs_you", bot = SessionBot("b-1", "Helper", home = true))
    private val side = Session("studio", "side", state = "needs_you", bot = SessionBot("b-1", "Helper"))
    private fun card(id: String, chat: Session) = Interaction(id, machineId = chat.machineId, sessionId = chat.sessionId, foldedUnder = chat.foldedUnder, kind = "question")

    /**
     * The Needs you filter's number, which is the list's rows and what the section adds to them, against the tab badge's own count
     * of the same [sessions] and [cards]. The section covers the main chat, so the list has no row for it. [asking]: the chats the
     * bot's row names a question of, unless it is not [named]. [listed]: the sessions the list has read.
     */
    private fun checkCount(what: String, expected: Int, sessions: List<Session>, asking: List<Session>, cards: List<Interaction> = asking.map { card("card-${it.sessionId}", it) },
        listed: List<Session> = sessions, named: Boolean = true) {
        fun rows(sessions: List<Session>, cards: List<Interaction>) = needsYouRows(needsYouCards(cards, sessions.associateBy { it.key }), needsYouWaiting(sessions))
        val bot = bot("Helper", AgentBotStatus.NeedsYou).copy(botId = "b-1", sessionId = "home",
            waiting = if (named) asking.mapIndexed { i, chat -> BotQuestion("q$i", sessionId = chat.sessionId) } else emptyList())
        assertEquals("$what: the badge", expected, needsYouBadge(rows(sessions, cards), sessions.associateBy { it.key }, AgentPreferences()))
        val covered = sessions.filter { it.bot?.home == true && it.machineId == bot.machineId }.mapTo(HashSet()) { it.key }
        val list = rows(listed.filter { it.key !in covered }, cards.filter { it.homeKey !in covered && it.sessionKey !in covered })
        val byKey = listed.associateBy { it.key }
        assertEquals("$what: the filter", expected, needsYouBadge(list, byKey, AgentPreferences()) + waitingBotsBeside(listOf(bot), list.mapTo(HashSet()) { it.key }, byKey, cards))
    }

    @Test fun theFilterLeavesOutTheMainChatTheTabsBadgeLeavesOut() {
        checkCount("the main chat asks", 1, listOf(home), listOf(home))
        checkCount("both ask", 2, listOf(home, side), listOf(home, side))
        for ((what, left) in mapOf("quiet" to home.copy(quiet = true), "archived" to home.copy(archived = true),
            "muted or held, as its manager says" to home.copy(view = AgentView(AgentPhase.NeedsYou, counted = false, rank = 0)))) for (named in listOf(true, false)) {
            checkCount("$what, questions named: $named", 0, listOf(left), listOf(left), named = named)
            checkCount("$what beside a side chat, questions named: $named", 1, listOf(left, side), listOf(left, side), named = named)
        }
        checkCount("an archived side chat", 0, listOf(side.copy(archived = true)), listOf(side))
        // The same ids on another computer are another bot's chats.
        val there = home.copy(machineId = "laptop", quiet = true)
        checkCount("quiet on another computer", 1, listOf(home, there), listOf(home), cards = listOf(card("here", home), card("there", there)))
    }

    @Test fun aFoldedSideChatWaitsInTheRowItIsFoldedInto() {
        fun folded(under: String) = side.copy(foldedUnder = under)
        val inMain = folded("home")
        checkCount("folded into the main chat", 1, listOf(home, inMain), listOf(inMain))
        checkCount("both ask", 1, listOf(home, inMain), listOf(home, inMain))
        checkCount("both ask, the side chat not read yet", 1, listOf(home, inMain), listOf(home, inMain), listed = listOf(home))
        val work = Session("studio", "work", state = "needs_you")
        checkCount("into a chat with a row of its own", 1, listOf(work, folded("work")), listOf(folded("work")), cards = listOf(card("w", work), card("s", folded("work"))))
        checkCount("into a quiet main chat", 0, listOf(home.copy(quiet = true), inMain), listOf(inMain))
    }

    @Test fun likeNamedBotsAreToldApartAndASessionsBotIsFoundByItsId() {
        val mine = bot("Helper").copy(botId = "b-1")
        val theirs = bot(" helper", machine = "laptop").copy(botId = "b-1")
        assertEquals(setOf(mine, theirs), likeNamedBots(listOf(mine, idle, theirs)))
        assertEquals(emptySet<AgentBot>(), likeNamedBots(listOf(mine, idle)))
        val chat = Session("laptop", "side", bot = SessionBot("b-1", "Helper"))
        assertEquals(theirs, listOf(mine, theirs).owning(chat))
        assertNull("a name alone is no identity", listOf(mine, theirs).owning(chat.copy(bot = SessionBot("", "Helper"))))
    }

    @Test fun needsYouKeepsTheOnesThatWaitAndEveryOtherFilterLeavesTheSectionOut() {
        assertEquals(listOf(asking, paused), rows(AgentListSettings(quick = AgentQuickFilter.NeedsYou, now = now)))
        for (filter in AgentQuickFilter.entries - AgentQuickFilter.All - AgentQuickFilter.NeedsYou)
            assertEquals(filter.name, emptyList<AgentBot>(), rows(AgentListSettings(quick = filter, now = now)))
        assertTrue(bot("Waits", AgentBotStatus.NeedsYou).waitsForYou)
        assertTrue(bot("Waits too", AgentBotStatus.Paused, needsYou = 1).waitsForYou)
        assertFalse(working.waitsForYou)
    }

    @Test fun theComputerFilterApplies() {
        assertEquals(listOf(paused, away), rows(AgentListSettings(machineFilter = "laptop", now = now)))
        assertEquals(emptyList<AgentBot>(), rows(AgentListSettings(machineFilter = "server", now = now)))
    }

    private fun search(query: String) = rows(AgentListSettings(query = query, now = now)).map { it.name }

    @Test fun aSearchFindsABotByItsNameAlone() {
        assertEquals(listOf("Research bot", "Release bot"), search("RE bot"))
        assertEquals(listOf("晨报机器人"), search("机器人")) // i18n-ignore: a bot's own name
        assertEquals("its agent, its words and its purpose are not searched", emptyList<String>(), search("claude"))
        assertEquals(rows().map { it.name }, search("  "))
    }

    @Test fun aSearchsConditionsAreReadAsForASession() {
        assertEquals(listOf("Research bot"), search("state:needs_you"))
        assertEquals(listOf("Old bot"), search("state:offline"))
        assertEquals(listOf("Research bot", "mybot", "Release bot"), search("machine:studio"))
        assertEquals(listOf("mybot"), search("state:working my"))
        assertEquals(listOf("Research bot", "晨报机器人", "Old bot", "mybot"), search("since:24h")) // i18n-ignore: a bot's own name
        // What a bot does not have, it does not match: a pin, a project.
        for (query in listOf("is:pinned", "project:app", "model:opus")) assertEquals(query, emptyList<String>(), search(query))
    }

    @Test fun aTimeTheHubDoesNotSayIsNone() {
        assertNull(bot("New", activeAt = null).activeAt)
        assertEquals(now, working.activeAt)
    }

    @Test fun aBotReadsAsASessionOfItsComputerForItsMark() {
        val session = asking.copy(agent = "paseo", agentLabel = "My Grok").asSession
        assertEquals("studio/chat-Research bot", session.key.path)
        assertEquals("My Grok", session.agentLabel)
        assertEquals("bot_mybot:endpoint", working.copy(sessionId = null).asSession.asSessionIdForTest())
    }

    private fun Session.asSessionIdForTest() = sessionId

    @Test fun coveredBotHomesFollowTheBotsSectionAndNeverHideUnreachableChats() {
        val noChat = bot("Ghost", machine = "studio").copy(sessionId = null)
        val bots = listOf(asking, working, paused, away, noChat)
        assertEquals(
            setOf(SessionKey("studio", "chat-Research bot"), SessionKey("studio", "chat-mybot"),
                SessionKey("laptop", "chat-晨报机器人"), SessionKey("laptop", "chat-Old bot")), // i18n-ignore: a bot's own name
            coveredBotHomesForList(bots, AgentListSettings(now = now)),
        )
        // Computer filter narrows coverage to bots shown for that computer.
        assertEquals(
            setOf(SessionKey("laptop", "chat-晨报机器人"), SessionKey("laptop", "chat-Old bot")), // i18n-ignore: a bot's own name
            coveredBotHomesForList(bots, AgentListSettings(machineFilter = "laptop", now = now)),
        )
        // Needs you only covers bots that wait for you; Working/Unread keep All's covered bots so they never reappear under a quick filter.
        assertEquals(
            setOf(SessionKey("studio", "chat-Research bot"), SessionKey("laptop", "chat-晨报机器人")), // i18n-ignore: a bot's own name
            coveredBotHomesForList(bots, AgentListSettings(quick = AgentQuickFilter.NeedsYou, now = now)),
        )
        for (filter in listOf(AgentQuickFilter.Working, AgentQuickFilter.Unread, AgentQuickFilter.BackgroundWaiting, AgentQuickFilter.Terminal, AgentQuickFilter.Feishu)) {
            assertEquals(
                filter.name,
                coveredBotHomesForList(bots, AgentListSettings(quick = AgentQuickFilter.All, now = now)),
                coveredBotHomesForList(bots, AgentListSettings(quick = filter, now = now)),
            )
        }
        // A search that hides a bot from the Bots section leaves its Home Chat uncovered so search still finds it.
        assertEquals(emptySet<SessionKey>(), coveredBotHomesForList(bots, AgentListSettings(query = "project:bots", now = now)))
        assertEquals(emptySet<SessionKey>(), coveredBotHomesForList(bots, AgentListSettings(query = "special-message-word", now = now)))
        assertEquals(
            setOf(SessionKey("studio", "chat-mybot")),
            coveredBotHomesForList(bots, AgentListSettings(query = "mybot", now = now)),
        )

        val homeSession = Session("studio", "chat-mybot", bot = SessionBot("b1", "mybot", home = true))
        val nonHomeSession = Session("studio", "chat-mybot", bot = SessionBot("b1", "mybot", home = false))
        val legacySession = Session("studio", "chat-mybot", bot = null)
        val covered = setOf(SessionKey("studio", "chat-mybot"))
        assertTrue(homeSession.isCoveredBotHome(covered))
        assertFalse(homeSession.isCoveredBotHome(emptySet()))
        assertFalse(nonHomeSession.isCoveredBotHome(covered))
        assertFalse(legacySession.isCoveredBotHome(covered))
    }

    @Test fun searchFieldsIncludeBotNameEvenWhenTitleDiffers() {
        val renamed = Session("studio", "chat-review", title = "Daily digest", bot = SessionBot("b1", "Reviewer", home = true))
        assertTrue(AgentQuery.parse("reviewer").admits(renamed, pinned = false, machineName = "Studio", now = now))
    }

    @Test fun coveredBotHomeChatsAreOmittedAcrossEveryGroupingPinsCountsAndEmptyGroups() {
        val machines = listOf(Machine("studio", "Mac Studio", online = true), Machine("laptop", "Laptop", online = true))
        val botHomeWorking = AgentSession(Session(
            "studio", "chat-mybot", title = "mybot", state = "working", agent = "claude",
            cwd = "/home/example/bots/mybot", repoRoot = "/home/example/bots/mybot", worktree = "/home/example/bots/mybot",
            spaceId = "sp-bot", spaceName = "mybot-space", spaceKind = "orca",
            bot = SessionBot("b-mybot", "mybot", home = true), updatedAt = now.toString(),
        ))
        val botHomeNeedsYou = AgentSession(Session(
            "laptop", "chat-ask", title = "Ask Bot", state = "needs_you", agent = "codex",
            cwd = "/home/example/bots/ask", repoRoot = "/home/example/bots/ask", worktree = "/home/example/bots/ask",
            spaceId = "sp-ask", spaceName = "ask-space", spaceKind = "orca",
            bot = SessionBot("b-ask", "Ask Bot", home = true), updatedAt = now.minusSeconds(30).toString(),
        ))
        val botHomeSideRun = AgentSession(Session(
            "studio", "bg-run-1", title = "Look around", state = "unread", agent = "claude",
            cwd = "/home/example/bots/mybot", foldedUnder = "chat-mybot",
            bot = SessionBot("b-mybot", "mybot", home = false), updatedAt = now.minusSeconds(10).toString(),
        ))
        val botNonHome = AgentSession(Session(
            "studio", "chat-side", title = "Manual Bot Chat", state = "unread", agent = "claude",
            cwd = "/home/example/site", repoRoot = "/home/example/site", worktree = "/home/example/site",
            spaceId = "sp-site", spaceName = "site", spaceKind = "orca",
            bot = SessionBot("b-mybot", "mybot", home = false), updatedAt = now.minusSeconds(40).toString(),
        ))
        val ordinary = AgentSession(Session(
            "studio", "work-1", title = "Fix login", state = "working", agent = "claude",
            cwd = "/home/example/site", repoRoot = "/home/example/site", worktree = "/home/example/site",
            spaceId = "sp-site", spaceName = "site", spaceKind = "orca",
            updatedAt = now.minusSeconds(20).toString(),
        ))
        val allSessions = listOf(botHomeWorking, botHomeNeedsYou, botHomeSideRun, botNonHome, ordinary)
        val covered = setOf(botHomeWorking.session.key, botHomeNeedsYou.session.key)
        val pins = AgentPreferences(sessions = listOf(botHomeWorking.id))
        val todos = listOf(Todo(id = "t1", title = "Bot todo", agents = listOf(TodoAgent("studio", "chat-mybot"))))
        val directions = DirectionTree(directions = listOf(Direction("d1", "Ops", tasks = listOf(
            DirectionTask("t1", "Bot todo", agents = listOf(DirectionAgent("studio", "chat-mybot"))),
        ))))

        for (grouping in listOf(
            AgentGrouping.Repo, AgentGrouping.MachineSpace, AgentGrouping.State, AgentGrouping.Todo,
            AgentGrouping.Machine, AgentGrouping.App, AgentGrouping.Recent, AgentGrouping.Direction, AgentGrouping.Space,
        )) {
            val result = buildAgentList(
                allSessions, machines, pins = pins,
                settings = AgentListSettings(grouping = grouping, now = now, coveredBotHomes = covered, hierarchy = true),
                todos = todos, directions = directions,
            )
            val ids = result.groups.flatMap { it.rows }.map { it.id }.toSet()
            assertFalse("${grouping.name}: covered working bot home omitted", botHomeWorking.id in ids)
            assertFalse("${grouping.name}: covered needs-you bot home omitted", botHomeNeedsYou.id in ids)
            assertFalse("${grouping.name}: folded bot side run stays folded, never orphaned", botHomeSideRun.id in ids)
            assertTrue("${grouping.name}: non-home bot chat kept", botNonHome.id in ids)
            assertTrue("${grouping.name}: ordinary session kept", ordinary.id in ids)
            assertFalse("${grouping.name}: empty Pinned section omitted", result.groups.any { it.id == "pinned" })
            assertFalse("${grouping.name}: empty laptop computer omitted", result.machines.any { it.machine.id == "laptop" })
            assertFalse("${grouping.name}: empty laptop group omitted", result.groups.any { it.id == "machine/laptop" })
            assertFalse("${grouping.name}: empty bot repo/space omitted", result.groups.any { "mybot" in it.id || "ask" in it.id })
            assertFalse("${grouping.name}: empty bot todo omitted", result.groups.any { it.id == "todo/t1" })
            assertFalse("${grouping.name}: empty bot direction omitted", result.groups.any { it.id == "direction/d1" })
            assertEquals("${grouping.name}: Working count excludes covered bot", 1, result.counts[AgentQuickFilter.Working])
            assertEquals("${grouping.name}: NeedsYou count excludes covered bot", 0, result.counts[AgentQuickFilter.NeedsYou])
            assertEquals("${grouping.name}: Unread count keeps non-home bot", 1, result.counts[AgentQuickFilter.Unread])
        }

        // With coveredBotHomes empty (section hidden), both Home Chats and their folders/computer/counts are back.
        val shownAll = buildAgentList(
            allSessions, machines, pins = pins,
            settings = AgentListSettings(grouping = AgentGrouping.Repo, now = now, coveredBotHomes = emptySet(), hierarchy = true),
        )
        val shownIds = shownAll.groups.flatMap { it.rows }.map { it.id }.toSet()
        assertTrue(botHomeWorking.id in shownIds)
        assertTrue(botHomeNeedsYou.id in shownIds)
        assertFalse("folded run stays folded under Home Chat", botHomeSideRun.id in shownIds)
        assertTrue(shownAll.groups.any { it.id == "pinned" })
        assertTrue(shownAll.machines.any { it.machine.id == "laptop" })
        assertEquals(2, shownAll.counts[AgentQuickFilter.Working])
        assertEquals(1, shownAll.counts[AgentQuickFilter.NeedsYou])
    }

    /**
     * Property test (#42034): across random machines, sessions, bots, filters, queries and groupings:
     * 1. Quick-filter counts are identical whichever quick filter is selected.
     * 2. Every Home Chat standing in the Bots section on the unfiltered (`All`) page is excluded from every count and from
     *    drawn rows under `All` and every non-`NeedsYou` filter.
     * 3. Each quick filter's count equals the number of rows that filter draws excluding the unfiltered Bots section rows.
     * 4. A bot without a row in the Bots section keeps its chat in the list and is counted.
     */
    @Test fun quickFilterCountsStayEqualAcrossSelectedFiltersOverRandomSessionsAndBots() {
        val groupings = listOf(
            AgentGrouping.Repo, AgentGrouping.MachineSpace, AgentGrouping.State, AgentGrouping.Todo,
            AgentGrouping.Machine, AgentGrouping.App, AgentGrouping.Recent, AgentGrouping.Direction, AgentGrouping.Space,
        )
        val liveStates = listOf("needs_you", "working", "unread", "idle")
        val machinePool = listOf(
            Machine("studio", "Mac Studio", online = true),
            Machine("laptop", "Laptop", online = true),
            Machine("server", "Build Server", online = true),
        )
        for (seed in 1..200) {
            val rng = Random(seed)
            val machines = machinePool.take(rng.nextInt(1, machinePool.size + 1))
            val bots = mutableListOf<AgentBot>()
            val sessions = mutableListOf<AgentSession>()
            val pins = mutableListOf<String>()
            var seq = 0

            fun randomPaneId(): String? = when (rng.nextInt(5)) {
                0 -> "herdr:1:${seq}"
                1 -> "orca:1:${seq}"
                2 -> "botmux:${seq}"
                else -> null
            }

            fun makeSession(
                machineId: String,
                sessionId: String,
                title: String,
                bot: SessionBot? = null,
                lastText: String = "plain text",
            ): AgentSession {
                val state = liveStates[rng.nextInt(liveStates.size)]
                val bgWaiting = state == "working" && rng.nextInt(3) == 0
                val pane = randomPaneId()
                val idx = seq++
                val cwd = "/home/example/work/repo-${idx % 3}"
                val session = Session(
                    machineId = machineId,
                    sessionId = sessionId,
                    title = title,
                    state = state,
                    agent = if (rng.nextBoolean()) "claude" else "codex",
                    cwd = cwd,
                    repoRoot = cwd,
                    worktree = cwd,
                    spaceId = "sp-${idx % 3}",
                    spaceName = "space-${idx % 3}",
                    spaceKind = if (pane?.startsWith("botmux:") == true) "botmux" else "orca",
                    paneId = pane,
                    backgroundWaiting = bgWaiting,
                    lastText = lastText,
                    bot = bot,
                    updatedAt = now.minusSeconds(idx.toLong() * 15L).toString(),
                )
                if (rng.nextInt(5) == 0) pins += session.key.path
                return AgentSession(session)
            }

            val botCount = rng.nextInt(1, 6)
            for (i in 0 until botCount) {
                val machine = machines[rng.nextInt(machines.size)]
                val status = AgentBotStatus.entries[rng.nextInt(AgentBotStatus.entries.size)]
                val needsYou = when {
                    status == AgentBotStatus.NeedsYou -> rng.nextInt(0, 3)
                    rng.nextInt(4) == 0 -> rng.nextInt(1, 3)
                    else -> 0
                }
                val openChatId = if (rng.nextInt(5) == 0) null else "bot-home-$i"
                val name = "Bot$i"
                val botEntry = AgentBot(
                    id = "bot-$i",
                    name = name,
                    machineId = machine.id,
                    sessionId = openChatId,
                    agent = "claude",
                    status = status,
                    needsYou = needsYou,
                    activeAtMs = now.minusSeconds(i.toLong() * 60L).toEpochMilli(),
                )
                val listedInSection = rng.nextInt(5) != 0
                if (listedInSection) bots += botEntry
                val chatSessionId = openChatId ?: "bot-unlinked-$i"
                val needle = if (rng.nextInt(3) == 0) "chat-only-needle" else "status update"
                sessions += makeSession(
                    machineId = machine.id,
                    sessionId = chatSessionId,
                    title = name,
                    bot = SessionBot(botEntry.id, name, home = true),
                    lastText = needle,
                )
                if (rng.nextInt(3) == 0) {
                    sessions += makeSession(
                        machineId = machine.id,
                        sessionId = "bot-side-$i",
                        title = "$name side",
                        bot = SessionBot(botEntry.id, name, home = false),
                    )
                }
            }

            val ordinaryCount = rng.nextInt(0, 7)
            for (i in 0 until ordinaryCount) {
                val machine = machines[rng.nextInt(machines.size)]
                val needle = if (rng.nextInt(3) == 0) "chat-only-needle" else "work item $i"
                sessions += makeSession(machine.id, "ord-$i", "Task $i", lastText = needle)
            }

            val grouping = groupings[rng.nextInt(groupings.size)]
            val machineFilter = if (rng.nextBoolean()) "" else machines[rng.nextInt(machines.size)].id
            val query = when (rng.nextInt(4)) {
                0 -> ""
                1 -> "Bot0"
                2 -> "chat-only-needle"
                else -> "Task"
            }
            val machineName: (String) -> String? = { id -> machines.firstOrNull { it.id == id }?.name }
            val prefPins = AgentPreferences(sessions = pins)
            val base = AgentListSettings(grouping = grouping, machineFilter = machineFilter, query = query, now = now, hierarchy = true)
            val allCovered = coveredBotHomesForList(bots, base.copy(quick = AgentQuickFilter.All), machineName)

            val results = AgentQuickFilter.entries.associateWith { filter ->
                val filterSettings = base.copy(quick = filter).withCoveredBotHomes(bots, machineName)
                buildAgentList(
                    sessions,
                    machines,
                    pins = prefPins,
                    settings = filterSettings,
                )
            }

            val expectedCounts = results.getValue(AgentQuickFilter.All).counts
            for (selected in AgentQuickFilter.entries) {
                val actual = results.getValue(selected)
                assertEquals(
                    "seed=$seed grouping=$grouping machineFilter='$machineFilter' query='$query' selected=$selected: counts must not depend on selected filter",
                    expectedCounts,
                    actual.counts,
                )
            }

            for (filter in AgentQuickFilter.entries) {
                val drawn = results.getValue(filter).groups.flatMap { it.rows }.distinctBy { it.id }
                if (filter != AgentQuickFilter.NeedsYou) {
                    assertTrue(
                        "seed=$seed filter=$filter: no unfiltered Bots section Home Chat is drawn",
                        drawn.none { it.session.isCoveredBotHome(allCovered) },
                    )
                }
                if (filter != AgentQuickFilter.All) {
                    val shownWithoutBotsSection = drawn.count { !it.isNestedSubtask && !it.session.isCoveredBotHome(allCovered) }
                    assertEquals(
                        "seed=$seed grouping=$grouping machineFilter='$machineFilter' query='$query' filter=$filter: count matches rows shown without Bots section rows",
                        shownWithoutBotsSection,
                        expectedCounts[filter],
                    )
                }
            }

            // A bot Home Chat without a row in the unfiltered Bots section stays drawn under All and under each filter it matches.
            val allDrawnIds = results.getValue(AgentQuickFilter.All).groups.flatMap { it.rows }.map { it.id }.toSet()
            val machineNamesMap = machines.associate { it.id to it.name }
            for (row in sessions) {
                if (row.session.bot?.home != true) continue
                if (!base.admits(row.session, prefPins, machineNamesMap, now)) continue
                val covered = row.session.isCoveredBotHome(allCovered)
                assertEquals(
                    "seed=$seed row=${row.id}: uncovered bot Home Chat stays in All list and covered one stays out",
                    !covered,
                    row.id in allDrawnIds,
                )
            }
            // Under NeedsYou, drawn rows keep #42107's rule: a bot without a NeedsYou row in Bots keeps its chat if it needs you.
            val needsYouCovered = coveredBotHomesForList(bots, base.copy(quick = AgentQuickFilter.NeedsYou), machineName)
            val needsYouDrawnIds = results.getValue(AgentQuickFilter.NeedsYou).groups.flatMap { it.rows }.map { it.id }.toSet()
            for (row in sessions) {
                if (row.session.bot?.home != true) continue
                if (!base.admits(row.session, prefPins, machineNamesMap, now)) continue
                if (!AgentQuickFilter.NeedsYou.matches(row)) continue
                assertEquals(
                    "seed=$seed row=${row.id}: NeedsYou drawn membership matches quickCovered",
                    !row.session.isCoveredBotHome(needsYouCovered),
                    row.id in needsYouDrawnIds,
                )
            }
        }
    }

    @Test fun coveredBotMachinesAndHubBotHomesSubtraction() {
        val noChat = bot("Ghost", machine = "studio").copy(sessionId = null)
        val bots = listOf(asking, working, paused, away, noChat)

        // Unfiltered and every quick filter cover the exact same computers (based on All).
        val allCovered = coveredBotMachinesForCounts(bots, AgentListSettings(now = now))
        assertEquals(setOf("studio", "laptop"), allCovered)
        for (filter in AgentQuickFilter.entries) {
            assertEquals(filter.name, allCovered, coveredBotMachinesForCounts(bots, AgentListSettings(quick = filter, now = now)))
        }

        // Computer filter excludes the filtered-out computer.
        assertEquals(setOf("laptop"), coveredBotMachinesForCounts(bots, AgentListSettings(machineFilter = "laptop", now = now)))

        // Name search matching no bot covers no computer; matching only 1 of 2 bots on studio leaves studio uncovered.
        assertEquals(emptySet<String>(), coveredBotMachinesForCounts(bots, AgentListSettings(query = "deploy", now = now)))
        assertEquals(emptySet<String>(), coveredBotMachinesForCounts(bots, AgentListSettings(query = "mybot", now = now)))
        assertEquals(setOf("studio"), coveredBotMachinesForCounts(listOf(working, noChat), AgentListSettings(query = "mybot", now = now)))

        // Hub counts with bot_homes subtract every dimension when all machines with bot homes are covered.
        val botHomes = SessionListCounts(
            total = 2,
            machine = mapOf("studio" to 2),
            project = mapOf("/bots/a" to 1, "/shared" to 1),
            group = mapOf("sp-bot" to 1, "sp-shared" to 1),
            state = mapOf("needs_you" to 1, "working" to 1),
            paneSource = mapOf("terminal" to 2),
            backgroundWaiting = 0,
            agentIntroducedUnread = 0,
        )
        val counts = SessionListCounts(
            total = 5,
            machine = mapOf("studio" to 5),
            project = mapOf("/bots/a" to 1, "/shared" to 4),
            group = mapOf("sp-bot" to 1, "sp-shared" to 4),
            state = mapOf("needs_you" to 2, "working" to 2, "unread" to 1),
            paneSource = mapOf("terminal" to 3, "feishu" to 1),
            backgroundWaiting = 1,
            agentIntroducedUnread = 1,
            revision = "r1",
            botHomes = botHomes,
        )
        val subtracted = counts.withoutCoveredBotHomes(setOf("studio"))
        assertEquals(3, subtracted.total)
        assertEquals(mapOf("studio" to 3), subtracted.machine)
        assertEquals(mapOf("/shared" to 3), subtracted.project)
        assertEquals(mapOf("sp-shared" to 3), subtracted.group)
        assertEquals(mapOf("needs_you" to 1, "working" to 1, "unread" to 1), subtracted.state)
        assertEquals(mapOf("terminal" to 1, "feishu" to 1), subtracted.paneSource)
        assertEquals(1, subtracted.backgroundWaiting)
        assertEquals(1, subtracted.agentIntroducedUnread)
        assertNull(subtracted.botHomes)

        // Uncovered computer or hub without bot_homes leaves counts untouched.
        assertEquals(counts, counts.withoutCoveredBotHomes(emptySet()))
        assertEquals(counts, counts.withoutCoveredBotHomes(setOf("laptop")))
        val legacy = counts.copy(botHomes = null)
        assertEquals(legacy, legacy.withoutCoveredBotHomes(setOf("studio")))

        // Per-machine subtraction checks each computer independently.
        assertEquals(2, counts.coveredMachineBotHomes("studio", setOf("studio")))
        assertEquals(0, counts.coveredMachineBotHomes("studio", setOf("laptop")))
        assertEquals(0, legacy.coveredMachineBotHomes("studio", setOf("studio")))
    }
}
