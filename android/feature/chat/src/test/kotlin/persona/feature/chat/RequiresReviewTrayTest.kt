package persona.feature.chat

import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session

/**
 * #28614: the chat tray's one-tap approval must not settle a `requires_review` tone proposal; the owner has to open
 * the full card. Ordinary permission cards keep their tray approval.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class RequiresReviewTrayTest {
    private val session = Session(machineId = "m1", sessionId = "s1", status = "blocked")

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
    fun trayApprovalRefusesRequiresReviewCard() {
        assertNull("A review-required card must not be approved from the tray", trayApproval(toneCard, session))
    }

    @Test
    fun trayApprovalKeepsOrdinaryCard() {
        val resolution = trayApproval(ordinaryCard, session)
        assertNotNull(resolution)
        assertEquals(true, resolution?.allow)
    }
}
