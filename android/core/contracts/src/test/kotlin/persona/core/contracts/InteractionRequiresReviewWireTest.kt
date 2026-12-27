package persona.core.contracts

import persona.core.contracts.generated.PendingCard
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * #28614: the manager's additive `requires_review` flag on an approval interaction (tone proposals) must survive
 * decoding and re-encoding, and stay absent/false on cards from older hubs.
 */
class InteractionRequiresReviewWireTest {
    private val toneCard = """
        {"id":"ix_tone_proposal_1","machine_id":"m1","session_id":"s1","kind":"permission",
         "tool_name":"persona_settings","summary":"Tone proposal: warmer greeting",
         "requires_review":true}
    """.trimIndent()

    @Test
    fun decodesRequiresReviewAndRoundTripsIt() {
        val ix = JsonCodec.decodeFromString<Interaction>(toneCard)
        assertEquals(true, ix.requiresReview)
        val wire = JsonCodec.encodeToString(ix)
        assertTrue(wire, wire.contains(""""requires_review":true"""))
        assertEquals(ix, JsonCodec.decodeFromString<Interaction>(wire))
    }

    @Test
    fun generatedPendingCardMirrorDecodesFlag() {
        val card = JsonCodec.decodeFromString<PendingCard>("""{"requires_review":true}""")
        assertEquals(true, card.requiresReview)
        assertNull(JsonCodec.decodeFromString<PendingCard>("""{}""").requiresReview)
    }

    @Test
    fun olderHubOmitsTheFlagAndDefaultsFalse() {
        val old = JsonCodec.decodeFromString<Interaction>(
            """{"id":"ix_old","machine_id":"m1","session_id":"s1","kind":"permission"}""",
        )
        assertEquals(false, old.requiresReview)
        assertFalse(JsonCodec.encodeToString(old).contains("requires_review"))
    }
}
