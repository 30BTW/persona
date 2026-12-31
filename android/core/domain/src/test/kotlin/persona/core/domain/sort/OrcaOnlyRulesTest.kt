package persona.core.domain.sort

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.BotBlockedCode
import persona.core.contracts.FleetItem
import persona.core.contracts.FleetState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.inOrcaOnly
import persona.core.domain.FailureAction
import persona.core.domain.FailureReason
import persona.core.domain.fleet.FleetSummary
import persona.core.domain.mapOperationFailure

/** What the shared rules make of a bot that is handled in Orca only (#51008). */
class OrcaOnlyRulesTest {
    private val able = SessionCapabilities(read = true, send = true, interrupt = true, approve = true, terminal = true, attach = true, close = true, rename = true)
    private val chat = Session("studio", "home", status = "working", sourceKind = "runtime", capabilities = able, bot = SessionBot("b-1", "Helper", home = true))

    private fun Session.offers() = listOf(canRead, canSend, canInterrupt, canApprove, canTerminal, canClose, canRename, canAttach, takeoverCapability != null)

    @Test fun nothingIsOfferedInItsChats() {
        assertEquals(List(8) { true } + false, chat.offers())
        assertEquals("a session its source lets do everything", List(9) { false }, chat.inOrcaOnly().offers())
        assertEquals("an older source", List(9) { false }, Session("studio", "home", bot = SessionBot("b-1", "Helper")).inOrcaOnly().offers())
    }

    @Test fun aBotStandsWhereItStood() {
        val bots = listOf(AgentBot("a", "Helper", "studio", sessionId = "home", status = AgentBotStatus.NeedsYou, needsYou = 2, activeAtMs = 5, botId = "b-1",
            waiting = listOf(BotQuestion("q1", "side", "Paint", "Which color?"))), AgentBot("b", "Reader", "studio", activeAtMs = 9), AgentBot("c", "Helper", "laptop", activeAtMs = 1, botId = "b-1"))
        val blocked = listOf(bots[0].inOrcaOnly()) + bots.drop(1)
        assertEquals(bots.sortedWith(agentBotOrder).map(AgentBot::id), blocked.sortedWith(agentBotOrder).map(AgentBot::id))
        assertEquals(1, blocked.count(AgentBot::waitsForYou))
        assertEquals("its badge row", waitingBotsBeside(bots.take(1), emptySet(), emptyMap()), waitingBotsBeside(blocked.take(1), emptySet(), emptyMap()))
        assertNull(blocked[0].chatOf(blocked[0].questions.single()))
    }

    /** Its cards stay where its sessions leave the list: the number is the same, and the twin on another computer counts for itself. */
    @Test fun aBlockedBotIsCountedOnce() {
        val card = Interaction("ix-1", "studio", "side", kind = "question", bot = SessionBot("b-1", "Helper"))
        val open = AgentBot("a", "Helper", "studio", status = AgentBotStatus.NeedsYou, needsYou = 1, sessionId = "home", botId = "b-1", waiting = listOf(BotQuestion("q1", "side")))
        val twin = AgentBot("a", "Helper", "laptop", status = AgentBotStatus.NeedsYou, needsYou = 1, botId = "b-1")
        val rows = setOf(card.sessionKey)
        val sessions = mapOf(card.sessionKey to Session("studio", "side", bot = card.bot))
        assertEquals(0, waitingBotsBeside(listOf(open), rows, sessions, listOf(card)))
        assertEquals(0, waitingBotsBeside(listOf(open.inOrcaOnly()), rows, emptyMap(), listOf(card.inOrcaOnly())))
        assertEquals("without a card its row alone counts it", 1, waitingBotsBeside(listOf(open.inOrcaOnly()), emptySet(), emptyMap()))
        assertEquals(1, waitingBotsBeside(listOf(open.inOrcaOnly(), twin), rows, emptyMap(), listOf(card.inOrcaOnly())))
    }

    @Test fun theRefusalIsWordedAsWhatItIs() {
        assertEquals(FailureReason.InOrcaOnly to FailureAction.None, mapOperationFailure(BotBlockedCode, "none", false).let { it.reason to it.action })
        // What became of an earlier try is not known: that comes first.
        assertEquals(FailureReason.Unknown, mapOperationFailure(BotBlockedCode, "unknown", false).reason)
    }

    @Test fun theLiveStatusDropsWhatItAsks() {
        val card = Interaction("ix-1", "studio", "side", kind = "question", summary = "Which color?", bot = SessionBot("b-1", "Helper"))
        val fleet = FleetState(needsYou = 2, items = listOf(FleetItem("studio/side", "Paint", "Studio", "question", "Which color?", "ix-1"),
            FleetItem("studio/other", "Build", "Studio", "question", "Ship it?", "ix-2")))
        assertEquals(fleet, FleetSummary.withoutOrcaWords(fleet, listOf(card)))
        val held = FleetSummary.withoutOrcaWords(fleet, listOf(card.inOrcaOnly()))
        assertEquals(fleet.copy(items = listOf(fleet.items[0].copy(title = "Helper", detail = ""), fleet.items[1])), held)
        assertFalse(held.toString().contains("Which color?"))
        assertTrue(held.items.all(FleetSummary::needsYou))
    }
}
