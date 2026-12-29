package persona.platform.notify

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FleetItem
import persona.core.contracts.FleetState
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ConnectionState
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.blocksQuickAllow

/** P0-02: outward cards never offer or accept quick Allow on notifications, lock screen, watch or Siri (U1-V2). */
class OutboundQuickAllowGuardTest {
    private val outwardCards: List<Pair<String, Interaction>> = listOf(
        "outward_write" to JsonCodec.decodeFromString(
            """{"id":"ix_outward_flag","machine_id":"m1","session_id":"s1","kind":"permission",
               "tool_name":"lark_send","summary":"Send update","outward_write":true}""",
        ),
        "editable_text" to JsonCodec.decodeFromString(
            """{"id":"ix_editable","machine_id":"m1","session_id":"s1","kind":"permission",
               "tool_name":"lark_send","summary":"Send update","editable_text":"Draft update for the team"}""",
        ),
        "message_preview" to JsonCodec.decodeFromString(
            """{"id":"ix_preview","machine_id":"m1","session_id":"s1","kind":"permission",
               "tool_name":"lark_send","summary":"Send update",
               "message_preview":{"target_name":"Ops room","body":"Ship the release on Friday."}}""",
        ),
        "decision_class" to JsonCodec.decodeFromString(
            """{"id":"ix_decision","machine_id":"m1","session_id":"s1","kind":"permission",
               "tool_name":"lark_send","summary":"Send update","decision_class":"outward"}""",
        ),
    )

    private val ordinaryCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_perm_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"Bash","summary":"Run tests"}""",
    )

    private fun fleetFor(card: Interaction) = FleetState(
        phase = "needsYou",
        needsYou = 1,
        items = listOf(FleetItem(id = "m1/s1", title = "Session", kind = "permission", interaction = card.id)),
    )

    @Test
    fun notificationAndLockScreenNeverOfferAllowForOutwardCards() {
        for ((label, card) in outwardCards) {
            assertTrue("$label blocksQuickAllow", card.blocksQuickAllow)
            assertEquals("$label notification actions", listOf("deny"), NotificationPolicy.actions(card).map { it.key })
            assertNull("$label notification resolution", NotificationPolicy.resolution(card, "allow", null))
            assertEquals(false, NotificationPolicy.resolution(card, "deny", null)?.allow)

            val status = OngoingStatus.from(ConnectionState.Online, fleetFor(card), pending = listOf(card))
            val keys = status.action?.buttons?.mapNotNull { it.key }.orEmpty()
            assertEquals("$label lock-screen buttons", listOf("deny"), keys)
            assertTrue("$label lock screen hides allow", "allow" !in keys)
        }
    }

    @Test
    fun nonConversationEntriesRefuseAllowAndAlwaysForOutwardCards() {
        for ((label, card) in outwardCards) {
            for (entry in listOf(
                AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut,
            )) {
                val allow = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
                assertFalse("$label Allow must be refused on $entry", allow.allowed)
                assertNull(allow.resolution)
                val always = AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry))
                assertFalse("$label Always must be refused on $entry", always.allowed)
                assertNull(always.resolution)
            }
        }
    }

    @Test
    fun ordinaryNonOutwardCardKeepsQuickAllow() {
        assertFalse(ordinaryCard.blocksQuickAllow)
        assertEquals(listOf("deny", "allow"), NotificationPolicy.actions(ordinaryCard).map { it.key })
        assertEquals(true, NotificationPolicy.resolution(ordinaryCard, "allow", null)?.allow)
        val status = OngoingStatus.from(ConnectionState.Online, fleetFor(ordinaryCard), pending = listOf(ordinaryCard))
        val keys = status.action?.buttons?.mapNotNull { it.key }.orEmpty()
        assertTrue(keys.contains("allow"))
    }
}
