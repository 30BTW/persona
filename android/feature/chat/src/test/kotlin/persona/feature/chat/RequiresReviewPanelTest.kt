package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Resolution
import persona.core.designsystem.PersonaTheme

/**
 * #28614: opening the complete approval card (the chat panel) is what unlocks Allow for a `requires_review` tone
 * proposal. The full card keeps Allow and Deny; only the collapsed quick paths are blocked.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp", application = QuestionTestApplication::class)
class RequiresReviewPanelTest {
    @get:Rule val rule = createComposeRule()

    private val toneCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_tone_proposal_1","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"persona_settings","summary":"Tone proposal: warmer greeting",
           "requires_review":true}""",
    )

    private val readOnlyCard: Interaction = JsonCodec.decodeFromString(
        """{"id":"ix_review_read","machine_id":"m1","session_id":"s1","kind":"permission",
           "tool_name":"Bash","summary":"Inspect local files","requires_review":true,
           "tool_input":{"command":"find ~/docs -maxdepth 2 | sort"}}""",
    )

    private fun show(card: Interaction): MutableList<Resolution> {
        val sent = mutableListOf<Resolution>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(400.dp)) {
                    InteractionPanel(
                        requests = listOf(card),
                        machine = null,
                        maxHeight = 1200.dp,
                        busyId = null,
                        uncertainIds = emptySet(),
                        onResolve = { _, answer -> sent += answer },
                        onTerminal = null,
                        onOverlay = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        return sent
    }

    @Test
    fun fullToneCardOffersEnabledAllowAndDeny() {
        show(toneCard)
        rule.onNodeWithText("Allow").assertIsEnabled()
        rule.onNodeWithText("Deny").assertIsDisplayed()
    }

    @Test
    fun fullCardAllowCommitsForReviewRequiredCard() {
        val sent = show(readOnlyCard)
        rule.onNodeWithText("Allow").assertIsEnabled().performClick()
        rule.waitForIdle()
        assertEquals(1, sent.size)
        assertEquals(true, sent.single().allow)
    }
}
