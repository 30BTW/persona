package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.ui.SpatialPermissionControls
import persona.spacepro.ui.SpatialWindowTheme
import persona.spacepro.ui.spatialOutboundAllowGate

/** P0-02/P0-04 SpacePro outward preview: canonical preview rendering, read-only editable body and full-preview Allow gate. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w420dp-h700dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProOutboundPreviewTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private val longBody = (1..8).joinToString("\n") { "Spatial message line $it" }
    private val outwardCard = Interaction(
        id = "spatial-outward",
        machineId = "hub",
        sessionId = "session",
        kind = "permission",
        toolName = "lark_send",
        outwardWrite = true,
        messagePreview = MessagePreview(
            targetName = "Team room",
            body = longBody,
            truncated = true,
            truncationReason = "preview_cap",
            originalRunes = 900,
        ),
    )

    @Test
    fun outwardGateRequiresCanonicalBodyAndExplicitExpand() {
        assertFalse(spatialOutboundAllowGate(outwardCard, previewExpanded = false))
        assertTrue(spatialOutboundAllowGate(outwardCard, previewExpanded = true))
        // Missing preview without editable text fails closed.
        val missing = outwardCard.copy(messagePreview = null)
        assertFalse(spatialOutboundAllowGate(missing, previewExpanded = true))
        // Editable text alone is a canonical readable body (shown read-only by default).
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body")
        assertTrue(spatialOutboundAllowGate(editable, previewExpanded = false))
    }

    @Test
    fun collapsedOutwardPreviewDisablesAllowUntilExpanded() {
        val resolved = mutableListOf<AnswerAction>()
        val state = persona.spacepro.state.SpatialUiState(pendingInteractions = listOf(outwardCard))
        rule.setContent {
            val drafts = persona.spacepro.ui.rememberSpatialAnswerDrafts(state)
            persona.spacepro.ui.PendingApprovalList(
                state = state,
                drafts = drafts,
                interactions = listOf(outwardCard),
                focusedOccurrence = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(outwardCard),
                onMarkPlanRead = {},
                onResolve = { _, action, _ -> resolved += action },
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-outbound-preview").assertExists()
        rule.onNodeWithTag("spacepro-outbound-truncation-notice").assertExists()
        // M9: the outward full-preview gate keeps Allow disabled while the body is folded.
        rule.onNodeWithTag("spacepro-permission-allow").assertIsNotEnabled()
        rule.onNodeWithTag("spacepro-outbound-expand").assertExists().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-allow").assertIsEnabled()
        assertTrue(resolved.isEmpty())
    }

    @Test
    fun editableBodyIsReadableBeforeTappingEdit() {
        val editable = outwardCard.copy(messagePreview = null, editableText = "Draft body shown read-only")
        rule.setContent {
            Column {
                SpatialPermissionControls(
                    interaction = editable,
                    isPrimaryCard = true,
                    onResolve = { _, _ -> },
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("spacepro-permission-editable-body").assertExists()
        rule.onNodeWithTag("spacepro-permission-edit-toggle").assertExists()
    }
}
