package persona.core.domain.sort

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.BotChat

/** One bot's chats in its picker, and the main chat it moved on to. */
class BotChatsTest {
    @Test fun theMainChatIsFirstAndRunsAndClosedChatsAreFolded() {
        val home = BotChat("c1", "home1", home = true, lastActiveMs = 5)
        val paint = BotChat("c2", "side1", "Paint", lastActiveMs = 90)
        val sketch = BotChat("c3", "side2", "Sketch", lastActiveMs = 90)
        val run = BotChat("c4", "run1", automatic = true, lastActiveMs = 100)
        val closed = BotChat("c5", title = "Old", closed = true, canOpen = true)
        val closedRun = BotChat("c6", automatic = true, closed = true, lastActiveMs = 1)
        val asSent = listOf(home, run, paint, sketch, closedRun, closed)
        assertEquals(BotChatGroups(listOf(home, paint, sketch), listOf(run), listOf(closedRun, closed)), groupBotChats(asSent))
        assertEquals("a main chat is never folded", listOf(home.copy(automatic = true)), groupBotChats(listOf(home.copy(automatic = true))).open)
        assertEquals(BotChatGroups(emptyList(), emptyList(), emptyList()), groupBotChats(emptyList()))
    }

    private val left = Session("studio", "old", bot = SessionBot("b-1", "Helper", home = false))
    private fun row(chat: String?, machine: String = "studio", bot: String = "b-1") = AgentBot("bot_a:endpoint", "Helper", machine, sessionId = chat, botId = bot)
    private fun home(id: String, machine: String = "studio", bot: String = "b-1") = Session(machine, id, bot = SessionBot(bot, "Helper", home = true))

    @Test fun theNewMainChatIsTheSameBotsOnTheSameComputer() {
        assertEquals(SessionKey("studio", "new"), replacedHome(left, listOf(row("new")), emptyList()))
        assertEquals("a session list may know it first", SessionKey("studio", "new"), replacedHome(left, listOf(row("old")), listOf(left, home("new"))))
        assertNull(replacedHome(left, listOf(row("new", machine = "laptop"), row("other", bot = "b-2")), listOf(home("new", machine = "laptop"), home("other", bot = "b-2"))))
        assertNull("none is known", replacedHome(left, listOf(row(null)), emptyList()))
    }

    @Test fun aChatThatStillIsTheMainOneOrWhoseRowSaysNothingIsLeftAlone() {
        assertNull(replacedHome(home("old"), listOf(row("new")), emptyList()))
        assertNull(replacedHome(left.copy(bot = null), listOf(row("new")), emptyList()))
    }

    @Test fun anAnswerGoesToTheMainChatOnlyWhileTheChatThatAskedIsClosed() {
        val closed = left.copy(status = "offline")
        val main = home("new").copy(status = "idle")
        fun goes(chat: Session? = closed, bots: List<AgentBot> = listOf(row("new")), sessions: List<Session> = listOf(closed, main)) = mainChatAnsweredFor(chat, bots, sessions)
        assertEquals(main.key, goes())
        assertEquals("the bot's row may lag or not be followed", listOf(main.key, main.key), listOf(goes(bots = listOf(row(null))), goes(bots = emptyList())))
        for (open in listOf("idle", "working", "blocked", "done", "interrupted", "unknown")) assertNull(open, goes(chat = closed.copy(status = open)))
        // The fold and which way round it is say nothing.
        assertEquals(main.key, goes(chat = closed.copy(foldedUnder = null)))
        assertNull(goes(chat = left.copy(status = "done", foldedUnder = "new")))
        // Not certain: no row, a closed chat still called the main one, no open main chat, two of them, or rows that disagree.
        assertNull(goes(chat = null))
        assertNull(goes(chat = home("old").copy(status = "offline")))
        assertNull(goes(sessions = listOf(closed)))
        assertNull(goes(sessions = listOf(closed, main.copy(status = "offline"))))
        assertNull(goes(sessions = listOf(closed, main, home("newer"))))
        assertNull(goes(bots = listOf(row("newer"))))
        assertNull(goes(bots = listOf(row("new").copy(status = persona.core.contracts.api.AgentBotStatus.Unavailable))))
        // The same bot id on another computer, and another bot on this one, are other bots.
        assertNull(goes(sessions = listOf(closed, home("new", machine = "laptop"), home("new", bot = "b-2"))))
        assertEquals(main.key, goes(sessions = listOf(closed, main, home("there", machine = "laptop")), bots = listOf(row("there", machine = "laptop"), row("new"))))
        assertNull("no bot's chat", goes(chat = closed.copy(bot = null)))
    }
}
