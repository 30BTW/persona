package persona.core.data

import kotlin.random.Random
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.BotRef
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot

/** What a hub said of the bots handled in Orca only, in whichever order its words come (#51008). */
class OrcaOnlyBookTest {
    private val helper = BotRef("studio", "b-1")
    private val bot = SessionBot("b-1", "Helper")
    private val home = SessionKey("studio", "home")
    private val side = SessionKey("studio", "side")
    private val listed = mapOf(home to bot.copy(home = true), side to bot)
    private fun row(blocked: Boolean, chat: String? = null, machine: String = "studio", id: String? = "b-1") =
        AgentBot("row-$machine", "Helper", machine, sessionId = chat, botId = id, blocked = blocked)
    private fun OrcaOnlyBook.read(vararg rows: AgentBot) = read(rows.toList(), ask())
    private fun book() = OrcaOnlyBook().apply { listed(listed) }

    @Test fun aBlockedRowHoldsTheBotsChatsAlsoOnceTheListIsWithoutThem() {
        val book = book()
        book.read(row(blocked = true))
        assertEquals(setOf(home, side), book.state.chats)
        book.listed(emptyMap())
        assertEquals(setOf(helper) to setOf(home, side), book.state.bots to book.state.chats)
        // The other way round: the list was faster than the row.
        val late = book().apply { listed(emptyMap()) }
        assertTrue(late.state.isEmpty)
        late.read(row(blocked = true))
        assertEquals(setOf(home, side), late.state.chats)
    }

    @Test fun theSameIdOnAnotherComputerAndTheSameNameAreOtherBots() {
        val twin = SessionKey("laptop", "home")
        val namesake = SessionKey("studio", "other")
        val book = OrcaOnlyBook().apply { listed(listed + (twin to bot) + (namesake to SessionBot("b-2", "Helper"))) }
        book.read(row(blocked = true), row(blocked = false, machine = "laptop"), row(blocked = true, id = null))
        assertEquals(setOf(helper), book.state.bots)
        assertFalse(book.state.holds(twin, bot))
        assertFalse(book.state.holds(namesake, SessionBot("b-2", "Helper")))
    }

    @Test fun aRowWithoutTheMarkFreesTheBotAndAChatOnlyOnceItIsOffered() {
        val book = book().apply { read(row(blocked = true)); listed(emptyMap()) }
        // The computer has not been read again yet: the bot is free, its chats are not known to be.
        book.read(row(blocked = false))
        assertEquals(emptySet<BotRef>(), book.state.bots)
        assertEquals(setOf(home, side), book.state.chats)
        assertEquals(setOf(helper), book.awaited())
        // Its row names the main chat, the list the other one.
        book.read(row(blocked = false, chat = "home"))
        assertEquals(setOf(side), book.state.chats)
        book.listed(mapOf(side to bot))
        assertTrue(book.state.isEmpty)
    }

    @Test fun aChatOutsideTheListIsOfferedByTheBotsOwn() {
        val book = book().apply { read(row(blocked = true)); listed(emptyMap()) }
        val early = book.ask()
        book.read(row(blocked = false))
        book.offered(helper, listOf("side"), book.ask())
        assertEquals(setOf(home), book.state.chats)
        book.blocked(home)
        book.offered(helper, listOf("home"), early)
        assertEquals("an answer from before it was refused again", setOf(home, side), book.state.chats)
    }

    @Test fun aChatThatComesBackToTheListSaysItToo() {
        val book = book().apply { blocked(home) }
        assertEquals(setOf(helper) to setOf(home, side), book.state.bots to book.state.chats)
        // Another update while the list still has the rows from before: no news.
        book.listed(listed + (SessionKey("studio", "third") to SessionBot("b-3", "Third")))
        assertEquals(setOf(helper), book.state.bots)
        book.listed(emptyMap())
        book.listed(mapOf(home to bot.copy(home = true)))
        assertEquals(emptySet<BotRef>() to setOf(side), book.state.bots to book.state.chats)
    }

    @Test fun aSlowAnswerFromBeforeTheBlockFreesNothing() {
        val book = book()
        val asked = book.ask()
        book.blocked(home, bot)
        book.read(listOf(row(blocked = false, chat = "home")), asked)
        assertTrue(book.state.holds(home, bot))
        book.read(row(blocked = false, chat = "home"))
        assertTrue(book.state.isEmpty)
    }

    @Test fun nothingIsConcludedFromWhatIsMissing() {
        val book = book().apply { read(row(blocked = true)) }
        book.read()
        book.read(row(blocked = true, machine = "laptop"))
        book.listed(emptyMap())
        assertTrue(book.state.holds(home, bot))
        val quiet = book()
        quiet.read(row(blocked = false))
        quiet.listed(emptyMap())
        quiet.read()
        assertTrue("an empty list, a row without a chat", quiet.state.isEmpty)
    }

    @Test fun aMarkInTheListHoldsAndItsEndThereFrees() {
        val book = book()
        book.listed(listed.mapValues { it.value.copy(blocked = true) })
        assertEquals(setOf(helper) to setOf(home, side), book.state.bots to book.state.chats)
        book.listed(listed)
        assertTrue(book.state.isEmpty)
    }

    /** A restart knows what was held. The list this phone kept is no news, whatever is in it; the hub's next one is. */
    @Test fun aRestartKeepsWhatIsHeld() {
        val kept = book().apply { read(row(blocked = true)); listed(emptyMap()) }.kept
        val after = OrcaOnlyBook(kept)
        assertEquals(setOf(helper) to setOf(home, side), after.state.bots to after.state.chats)
        after.listed(listed)
        assertEquals(setOf(helper), after.state.bots)
        after.listed(emptyMap())
        after.listed(listed)
        assertTrue(after.state.isEmpty)
    }

    @Test fun aRefusedChatNobodyKnowsTheBotOfIsHeldAloneUntilItIsListed() {
        val loose = SessionKey("studio", "loose")
        val book = book().apply { blocked(loose) }
        assertEquals(emptySet<BotRef>() to setOf(loose), book.state.bots to book.state.chats)
        book.read(row(blocked = false, chat = "home"))
        assertEquals(setOf(loose), book.state.chats)
        book.listed(listed + (loose to SessionBot("b-9", "Loose")))
        assertTrue(book.state.isEmpty)
    }

    /** Its own row says whose chat it is, and offers it only once the bot was said to be free: the row may be from before the block. */
    @Test fun aRefusedChatIsBackByItsOwnRowOnceItsBotIsFree() {
        val loose = SessionKey("studio", "loose")
        val book = book().apply { blocked(loose) }
        assertEquals(listOf(loose), book.waiting())
        book.found(loose, bot, book.ask())
        assertEquals("nobody has said that its bot is free", setOf(loose), book.state.chats)
        book.read(row(blocked = true))
        assertEquals("not while its bot is blocked", emptyList<SessionKey>(), book.waiting())
        book.found(loose, bot, book.ask())
        assertTrue(loose in book.state.chats)
        book.read(row(blocked = false))
        assertTrue(loose in book.state.chats && loose in book.waiting())
        val early = book.ask()
        book.blocked(loose, bot)
        book.read(row(blocked = false))
        book.found(loose, bot, early)
        assertTrue("an answer from before it was refused again", loose in book.state.chats)
        book.found(loose, bot, book.ask())
        assertFalse(loose in book.state.chats)
        book.read(row(blocked = true))
        assertTrue("whose it is stays known", loose in book.state.chats)
    }

    /** A bot that was entered by hand: its row has a bot only while that is blocked. */
    @Test fun theRowThatSaidItIsBlockedSaysThatItIsFree() {
        val held = book().apply { read(row(blocked = true)) }
        assertEquals(setOf("row-studio"), held.heldRows)
        held.read(emptyList(), held.ask(), setOf("another row"))
        held.read(row(blocked = true, machine = "laptop"))
        assertEquals(setOf(helper, BotRef("laptop", "b-1")), held.state.bots)
        for (book in listOf(held, OrcaOnlyBook(held.kept))) {
            val asked = book.ask()
            book.blocked(helper)
            book.read(emptyList(), asked, setOf("row-studio"))
            assertTrue("an answer from before the last word", helper in book.state.bots)
            book.read(emptyList(), book.ask(), setOf("row-studio"))
            assertEquals(setOf(BotRef("laptop", "b-1")), book.state.bots)
            assertEquals(setOf("row-laptop"), book.heldRows)
        }
    }

    /** A bot that is found and entered by hand as well has two rows, and for a moment only one of them says it. */
    @Test fun oneOfTwoRowsThatSaysItIsEnough() {
        val byHand = row(blocked = true).copy(id = "by-hand")
        for (answer in listOf(listOf(byHand, row(blocked = false, chat = "home")), listOf(row(blocked = false, chat = "home"), byHand))) {
            val book = book()
            book.read(answer, book.ask())
            assertEquals(setOf(helper) to setOf(home, side), book.state.bots to book.state.chats)
            book.read(listOf(row(blocked = true)), book.ask(), setOf("by-hand"))
            assertEquals("the other row still says it", setOf(helper), book.state.bots)
            book.read(listOf(row(blocked = false, chat = "home")), book.ask(), setOf("by-hand"))
            assertTrue(book.state.isEmpty)
        }
    }

    /**
     * A hub that blocks and unblocks two bots at random. Its pushes come in order, its answers whenever they do, each as the
     * hub was at some moment between question and answer. Whatever overtook what: after the hub's last words both agree.
     */
    @Test fun whateverOvertakesWhatBothAgreeInTheEnd() {
        repeat(3_000) { seed ->
            val random = Random(seed)
            val book = OrcaOnlyBook()
            val bots = listOf("b-1", "b-2")
            val blocked = HashMap<String, Boolean>()
            fun list() = bots.filter { blocked[it] != true }.associate { SessionKey("studio", "chat-$it") to SessionBot(it, "Helper", home = true) }
            fun rows() = bots.map { AgentBot(it, "Helper", "studio", sessionId = "chat-$it".takeIf { _ -> blocked[it] != true }, botId = it, blocked = blocked[it] == true) }
            val pushes = ArrayDeque<() -> Unit>()
            val answers = ArrayList<() -> Unit>()
            fun ask() { val asked = book.ask(); val rows = rows(); answers += { book.read(rows, asked) } }
            book.listed(list())
            repeat(24) {
                when (random.nextInt(6)) {
                    0, 1 -> { val bot = bots.random(random); blocked[bot] = blocked[bot] != true; val list = list(); pushes += { book.listed(list) }; if (random.nextBoolean()) pushes += ::ask }
                    2 -> pushes.removeFirstOrNull()?.invoke()
                    3 -> if (answers.isNotEmpty()) answers.removeAt(random.nextInt(answers.size))()
                    4 -> ask()
                    else -> bots.random(random).let { if (blocked[it] == true) book.blocked(SessionKey("studio", "chat-$it")) }
                }
            }
            while (pushes.isNotEmpty()) pushes.removeFirst()()
            while (answers.isNotEmpty()) answers.removeAt(random.nextInt(answers.size))()
            ask(); answers.single()()
            for (bot in bots) assertEquals("seed $seed, $bot", blocked[bot] == true, book.state.holds(SessionKey("studio", "chat-$bot"), SessionBot(bot, "Helper")))
        }
    }
}
