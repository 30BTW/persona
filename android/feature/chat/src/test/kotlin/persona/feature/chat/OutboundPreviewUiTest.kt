package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.designsystem.PersonaTheme
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft

/** P0-02/P0-04 outbound preview UI: canonical block, full editable body, expandable summary, truncation notice. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp")
class OutboundPreviewUiTest {
    @get:Rule val rule = createComposeRule()

    private fun layoutOf(tag: String): TextLayoutResult {
        val layouts = mutableListOf<TextLayoutResult>()
        val ok = rule.onNodeWithTag(tag, useUnmergedTree = true).fetchSemanticsNode()
            .config[SemanticsActions.GetTextLayoutResult].action!!(layouts)
        assertTrue(ok)
        return layouts.last()
    }

    @Test
    fun outboundPreviewBlockRendersCanonicalMetadataBodyExpandAndTruncationNotice() {
        val body = (1..8).joinToString("\n") { "Message line $it" }
        val card = Interaction(
            id = "ix-preview",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "lark_send",
            outwardWrite = true,
            senderOptions = null,
            messagePreview = MessagePreview(
                targetName = "Ops room",
                mentions = listOf("Alice"),
                body = body,
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 8001,
                senderLabel = "Persona Bot",
                attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // M7: InteractionPanel's form renders OutboundPreviewBlock.
        rule.onNodeWithTag("outbound-preview").assertExists()
        rule.onNodeWithTag("outbound-preview-target").assertTextContains("Ops room", substring = true)
        rule.onNodeWithTag("outbound-preview-mentions").assertTextContains("@Alice", substring = true)
        rule.onNodeWithTag("outbound-preview-sender").assertTextContains("Persona Bot", substring = true)
        rule.onNodeWithTag("outbound-preview-attachments").assertTextContains("report.pdf", substring = true)
        rule.onNodeWithTag("outbound-preview-reply").assertTextContains("Quoted original", substring = true)
        rule.onNodeWithTag("outbound-preview-truncation-notice").assertIsDisplayed()
            .assertTextContains("8001", substring = true)
        rule.onNodeWithTag("outbound-preview-body").assertTextEquals(body)
        val collapsed = layoutOf("outbound-preview-body")
        assertTrue("long body starts folded", collapsed.hasVisualOverflow)
        assertEquals("folded body lines", 4, collapsed.lineCount)

        rule.onNodeWithTag("outbound-preview-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        val expanded = layoutOf("outbound-preview-body")
        assertFalse("expanded body shows full text", expanded.hasVisualOverflow)
        assertEquals("expanded body lines", 8, expanded.lineCount)
    }

    @Test
    fun editableTextSectionShowsFullBodyBeforeTappingEdit() {
        val original = "Original editable body\nSecond line"
        val card = Interaction(
            id = "ix-editable",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "lark_send",
            editableText = original,
            senderOptions = null,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) {
                    InteractionForm(
                        interaction = card,
                        machine = null,
                        draft = AnswerDraft(),
                        update = {},
                        busy = false,
                        uncertain = false,
                        full = true,
                        onAnswer = { _, _, _ -> },
                        onTerminal = null,
                        onExpand = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // M6: the body is read-only visible by default, not hidden behind the Edit button alone.
        rule.onNodeWithTag("permission-editable-text-body").assertIsDisplayed().assertTextEquals(original)
        rule.onNodeWithTag("permission-edit-text-toggle").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("permission-edit-text-input").assertExists()
    }

    @Test
    fun permissionSummaryExpandsBeyondTwoLines() {
        val command = (1..6).joinToString("\n") { "echo line-$it" }
        val card = Interaction(
            id = "ix-bash",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "Bash",
            toolInput = JsonObject(mapOf("command" to JsonPrimitive(command))),
            summary = null,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column(Modifier.width(380.dp)) { PermissionRequestSummary(card) }
            }
        }
        rule.waitForIdle()
        val collapsed = layoutOf("permission-request-summary")
        assertEquals("summary starts at two lines", 2, collapsed.lineCount)
        assertTrue(collapsed.hasVisualOverflow)
        rule.onNodeWithTag("permission-summary-expand").assertIsDisplayed().performClick()
        rule.waitForIdle()
        val expanded = layoutOf("permission-request-summary")
        assertEquals("expanded summary shows all lines", 6, expanded.lineCount)
        assertFalse(expanded.hasVisualOverflow)
    }
}
