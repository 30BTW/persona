package persona.core.domain.answer

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec

/**
 * #28614: a manager-owned `requires_review` approval (an `ix_tone_proposal_` tone card) must not be blindly
 * allowed from any quick-answer entry; only the full conversation card may commit Allow. Deny keeps its behavior.
 */
class RequiresReviewAnswerTest {
    private val toneCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_tone_proposal_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"persona_settings","summary":"Tone proposal: warmer greeting",
           "requires_review":true}""",
    )

    private val ordinaryCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_perm_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"Bash","summary":"Run tests"}""",
    )

    @Test
    fun blocksQuickAllowPredicateIncludesRequiresReview() {
        assertTrue(toneCard.blocksQuickAllow)
        assertFalse(ordinaryCard.blocksQuickAllow)
    }

    @Test
    fun quickAnswerEntriesCannotAllowOrAlwaysAReviewCard() {
        for (entry in listOf(
            AnswerEntry.Notification,
            AnswerEntry.LockScreen,
            AnswerEntry.Watch,
            AnswerEntry.SiriShortcut,
        )) {
            val allow = AnswerBuilder.build(toneCard, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must be refused on $entry", allow.allowed)
            val always = AnswerBuilder.build(toneCard, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Always must be refused on $entry", always.allowed)
        }
    }

    @Test
    fun denyStillWorksFromQuickEntries() {
        // SiriShortcut's shared policy offers Allow only, so there is no Deny action to keep there.
        for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch)) {
            val deny = AnswerBuilder.build(toneCard, AnswerAction.Deny, AnswerDraft(), AnswerContext(entry = entry))
            assertTrue("Deny must stay available on $entry", deny.allowed)
            assertFalse(deny.resolution!!.allow == true)
        }
    }

    @Test
    fun fullConversationCardCanAllowAfterReview() {
        val result = AnswerBuilder.build(
            toneCard,
            AnswerAction.Allow,
            AnswerDraft(),
            AnswerContext(entry = AnswerEntry.Conversation),
        )
        assertTrue(result.allowed)
        assertTrue(result.resolution!!.allow == true)
    }

    @Test
    fun ordinaryCardKeepsQuickAllowBehavior() {
        for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.SiriShortcut)) {
            val allow = AnswerBuilder.build(ordinaryCard, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertTrue("Ordinary permission stays quick-allowable on $entry", allow.allowed)
        }
        assertFalse(ordinaryCard.blocksQuickAllow)
    }
}
