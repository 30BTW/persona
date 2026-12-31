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
        assertEquals("an answer from before it was refused again", setOf(home), book.state.chats)
    }

    @Test fun aChatThatComesBackToTheListSaysItToo() {
        val book = book().apply { read(row(blocked = true)) }
        assertEquals(setOf(helper) to setOf(home, side), book.state.bots to book.state.chats)
        // Another update while the list still has the rows from before: no news.
        book.listed(listed + (SessionKey("studio", "third") to SessionBot("b-3", "Third")))
        assertEquals(setOf(helper), book.state.bots)
        book.listed(emptyMap())
        book.listed(mapOf(home to bot.copy(home = true)))
        assertEquals(emptySet<BotRef>() to setOf(side), book.state.bots to book.state.chats)
        assertTrue("a list can be older than the block, so the row is asked", book.doubt)
    }

    /** A mark on a session or a card and a refusal are said when the bot's folder is blocked, and when only the one the chat works in is. */
    @Test fun aWordAboutOneChatHoldsItAloneAndItsBotsRowDecidesAboutTheOthers() {
        for (say in listOf<OrcaOnlyBook.() -> Unit>({ blocked(side) }, { blocked(side, bot.copy(blocked = true)) }, { listed(listed + (side to bot.copy(blocked = true))) })) {
            val book = book()
            assertFalse(book.doubt)
            book.say()
            assertEquals(emptySet<BotRef>() to setOf(side), book.state.bots to book.state.chats)
            assertFalse(book.state.holds(home, bot))
            assertTrue(book.doubt)
            val whole = OrcaOnlyBook(book.kept).apply { listed(listed) }
            // The bot is free: only this chat's folder is blocked. That its row was read, or that the list changes elsewhere, is no news of it.
            book.read(listOf(row(blocked = false, chat = "home")), book.askRows())
            assertFalse("asked and answered", book.doubt)
            assertEquals(emptySet<BotRef>() to setOf(side), book.state.bots to book.state.chats)
            // The bot is blocked: all of its chats are.
            assertTrue("a restart asks as well", whole.doubt)
            assertEquals(setOf(side), whole.state.chats)
            whole.read(listOf(row(blocked = true)), whole.askRows())
            assertEquals(setOf(helper) to setOf(home, side), whole.state.bots to whole.state.chats)
            whole.listed(emptyMap()); whole.read(row(blocked = false, chat = "home")); whole.listed(listed)
            assertTrue(whole.state.isEmpty)
        }
    }

    @Test fun aChatThatIsHeldByItselfWaitsForTheHubToOfferIt() {
        val book = book().apply { blocked(side); read(listOf(row(blocked = false, chat = "home")), askRows()) }
        book.listed(listed + (SessionKey("studio", "third") to SessionBot("b-3", "Third")))
        assertEquals("the list from before is still there", setOf(side), book.state.chats)
        book.listed(listed - side)
        book.read(row(blocked = true))
        book.read(row(blocked = false, chat = "home"))
        assertEquals("its bot was blocked too, and is not any more", setOf(side), book.state.chats)
        book.listed(listed)
        assertTrue(book.state.isEmpty)
    }

    /** The row goes on naming a chat that was refused by itself. Taken for an answer, the chat would open and be refused again for ever. */
    @Test fun aRowThatNamesAChatTakesBackNoRefusalOfIt() {
        val book = book().apply { blocked(home) }
        repeat(3) { book.read(listOf(row(blocked = false, chat = "home")), book.askRows()) }
        book.read(row(blocked = true))
        book.read(row(blocked = false, chat = "home"))
        assertEquals(setOf(home), book.state.chats)
        book.listed(emptyMap()); book.listed(listed)
        assertTrue(book.state.isEmpty)
    }

    /** Its own row says it is blocked: that is a word about this chat, and its bot is asked for once, not with every such answer. */
    @Test fun anOwnRowThatSaysItIsBlockedAsksForItsBotOnce() {
        val loose = SessionKey("studio", "loose")
        val marked = bot.copy(blocked = true)
        val book = book().apply { blocked(loose); read(emptyList(), askRows()) }
        book.found(loose, marked, book.ask())
        assertTrue(book.doubt)
        assertEquals(setOf(loose), book.state.chats)
        book.read(listOf(row(blocked = false, chat = "home")), book.askRows())
        repeat(3) { book.found(loose, marked, book.ask()) }
        assertFalse(book.doubt)
        assertEquals(emptySet<BotRef>() to setOf(loose), book.state.bots to book.state.chats)
        book.read(row(blocked = true))
        assertEquals("its other chats are known as well", setOf(home, side, loose), book.state.chats)
        // The bot is free again and its main chat, which was only held with it, says that it is blocked by itself: the bot's row does not open it.
        book.listed(emptyMap()); book.read(row(blocked = false))
        book.found(home, marked, book.ask())
        book.read(row(blocked = false, chat = "home"))
        assertTrue(home in book.state.chats)
    }

    @Test fun aSlowAnswerFromBeforeTheBlockFreesNothing() {
        val book = book()
        val asked = book.ask()
        book.blocked(home, bot)
        book.read(listOf(row(blocked = false, chat = "home")), asked)
        assertTrue(book.state.holds(home, bot))
        book.read(row(blocked = false, chat = "home"))
        book.found(home, bot, asked)
        assertTrue(book.state.holds(home, bot))
        book.found(home, bot, book.ask())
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
        assertEquals(emptySet<BotRef>() to setOf(home, side), book.state.bots to book.state.chats)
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

    /** At a start the kept card, with its mark, is read before the kept list. The list is not one that the chat has come back to. */
    @Test fun aKeptCardThatIsReadBeforeTheKeptListLetsNothingGo() {
        for (kept in listOf(book().apply { read(row(blocked = true)) }, book().apply { blocked(home) }, book().apply { read(row(blocked = true)); blocked(home) })) {
            val after = OrcaOnlyBook(kept.kept)
            after.blocked(home, bot.copy(blocked = true))
            after.listed(listed)
            assertEquals(kept.state, after.state)
            // The hub's own list is news: without the chat, and with it again.
            after.listed(listed - home)
            assertTrue(home in after.state.chats)
            after.listed(listed)
            assertFalse(home in after.state.chats)
        }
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
     * A hub that blocks and unblocks at random two bots, and of each a side chat by itself. Its pushes come in order, its answers
     * whenever they do, each as the hub was when it was asked. Whatever overtook what: after the hub's last words both agree.
     */
    @Test fun whateverOvertakesWhatBothAgreeInTheEnd() {
        repeat(6_000) { seed ->
            val random = Random(seed)
            val book = OrcaOnlyBook()
            val bots = listOf("b-1", "b-2")
            val rules = HashSet<String>()
            /** The chats something was said of since they are blocked. Of the others the list alone tells, by leaving them out. */
            val told = HashSet<SessionKey>()
            fun home(bot: String) = SessionKey("studio", "home-$bot")
            fun side(bot: String) = SessionKey("studio", "side-$bot")
            fun blocked(chat: SessionKey) = chat.sessionId in rules || chat.sessionId.substringAfter('-') in rules
            fun list() = bots.flatMap { listOf(home(it), side(it)) }.filterNot(::blocked).associateWith { SessionBot(it.sessionId.substringAfter('-'), "Helper") }
            fun rows() = bots.map { AgentBot(it, "Helper", "studio", sessionId = "home-$it".takeUnless { _ -> it in rules }, botId = it, blocked = it in rules) }
            val pushes = ArrayDeque<() -> Unit>()
            val answers = ArrayList<() -> Unit>()
            fun ask() { val asked = book.askRows(); val rows = rows(); answers += { book.read(rows, asked) } }
            fun askOne() { book.waiting().randomOrNull(random)?.let { chat -> val asked = book.ask(); val row = list()[chat]; answers += { row?.let { book.found(chat, it, asked) } } } }
            book.listed(list())
            repeat(30) {
                when (random.nextInt(8)) {
                    0, 1 -> { val rule = (bots + bots.map { "side-$it" }).random(random); if (!rules.add(rule)) rules -= rule; told.removeAll { !blocked(it) }; val list = list(); pushes += { book.listed(list) }; if (random.nextBoolean()) pushes += ::ask }
                    2, 3 -> pushes.removeFirstOrNull()?.invoke()
                    4 -> if (answers.isNotEmpty()) answers.removeAt(random.nextInt(answers.size))()
                    5 -> ask()
                    6 -> askOne()
                    else -> bots.flatMap { listOf(home(it), side(it)) }.random(random).let {
                        // Of a chat that can be blocked by itself nothing else is ever said, so its word is one of the pushes, in their order.
                        if (blocked(it)) { told += it; if (it.sessionId.startsWith("side") && pushes.isNotEmpty()) pushes += { book.blocked(it) } else book.blocked(it) }
                    }
                }
            }
            while (pushes.isNotEmpty()) pushes.removeFirst()()
            while (answers.isNotEmpty()) answers.removeAt(random.nextInt(answers.size))()
            ask(); answers.single()(); answers.clear()
            assertFalse("seed $seed", book.doubt)
            // What is left to ask for once the list of sessions has changed.
            for (chat in book.waiting()) list()[chat]?.let { book.found(chat, it, book.ask()) }
            for (bot in bots) for (chat in listOf(home(bot), side(bot))) {
                val held = book.state.holds(chat, SessionBot(bot, "Helper"))
                if (!blocked(chat)) assertFalse("seed $seed, $chat is free, rules $rules", held)
                else if (bot in rules || chat in told) assertTrue("seed $seed, $chat is held, rules $rules", held)
            }
        }
    }
}
