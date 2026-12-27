package persona.feature.agents

import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.answer.AnswerAction
import java.time.Instant

/**
 * #28614: list rows and the Glass "needs you" card must offer only "View request" for a `requires_review` tone
 * proposal; Allow is available only after opening the full card. Ordinary permission rows keep quick Allow.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp")
class RequiresReviewRequestCardTest {
    @get:Rule val rule = createComposeRule()
    private val now = Instant.parse("2026-11-20T08:00:00Z")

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
    fun requestCardOpensReviewInsteadOfAllowing() {
        val answers = mutableListOf<AnswerAction>()
        var opened = 0
        rule.setContent {
            PersonaTheme(style = AppStyle.Board, darkTheme = false, reduceMotion = true) {
                RequestCard(
                    request = toneCard,
                    machine = "Workstation",
                    metadata = AgentsMetadata(),
                    now = now,
                    online = true,
                    delivery = null,
                    onOpen = { opened++ },
                    onAnswer = { _, action, _, _ -> answers += action },
                )
            }
        }
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        rule.onNodeWithText("View request").performClick()
        assertEquals(1, opened)
        assertTrue(answers.isEmpty())
    }

    @Test
    fun glassNeedsYouCardOpensReviewInsteadOfAllowing() {
        val answers = mutableListOf<AnswerAction>()
        var opened = 0
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                GlassNeedsYouCardRow(
                    request = toneCard,
                    machine = "Workstation",
                    now = now,
                    online = true,
                    delivery = null,
                    showsPlace = true,
                    onOpen = { opened++ },
                    onAnswer = { _, action, _, _ -> answers += action },
                )
            }
        }
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        rule.onNodeWithText("View request").performClick()
        assertEquals(1, opened)
        assertTrue(answers.isEmpty())
    }

    @Test
    fun ordinaryCardKeepsQuickAllow() {
        val answers = mutableListOf<AnswerAction>()
        rule.setContent {
            PersonaTheme(style = AppStyle.Board, darkTheme = false, reduceMotion = true) {
                RequestCard(
                    request = ordinaryCard,
                    machine = "Workstation",
                    metadata = AgentsMetadata(),
                    now = now,
                    online = true,
                    delivery = null,
                    onOpen = {},
                    onAnswer = { _, action, _, _ -> answers += action },
                )
            }
        }
        rule.onNodeWithText("Allow").performClick()
        assertEquals(listOf(AnswerAction.Allow), answers)
    }
}
