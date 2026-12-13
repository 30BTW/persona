package persona.feature.settings

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.generated.ModelDirectionLead
import persona.core.contracts.generated.SessionID
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme

/**
 * Saving a direction pin closes its editor. The save must outlive the editor item: it reloads the pins and says
 * "Pinned …" (found on a device, where the editor's own scope was cancelled before either happened).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-xhdpi")
class ModelSwitchAllPinPageTest {
    @get:Rule val rule = createComposeRule()

    // Edit opens the editor with the pin's own effort, and saving sends it back (#30537 review).
    @Test fun editingAPinFromThePageKeepsItsEffort() {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf(persona.core.contracts.generated.ModelDirectionPin(SessionID("lead-1"), "launcher.claude", "claude-default", "high"))
            leads = listOf(ModelDirectionLead(SessionID("lead-1"), "Release lead", pinned = true))
            picks = emptyList()
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        val notices = mutableListOf<String>()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides object : AppFeedback {
                override fun failure(error: Throwable, operation: Boolean) = false
                override fun notice(message: String): Boolean { notices += message; return true }
            }) {
                PersonaTheme { ModelSwitchAllPage(model) {} }
            }
        }
        val list = rule.onNode(hasScrollToNodeAction())
        list.performScrollToNode(hasTestTag("direction-pin-lead-1"))
        rule.onNodeWithTag("direction-pin-lead-1").performClick()
        list.performScrollToNode(hasTestTag("direction-pin-save"))
        rule.onNodeWithTag("direction-pin-save").performClick()
        rule.waitUntil(5_000) { notices.isNotEmpty() }
        assertEquals(listOf(persona.core.contracts.generated.ModelDirectionPinRequest("launcher.claude", "claude-default", "high")), hub.pinRequests)
        assertEquals(listOf("Pinned “Release lead” to Claude Code · claude-default · high"), notices)
    }

    @Test fun savingAPinReloadsTheRowAndSaysSoAfterTheEditorCloses() {
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf()
            leads = listOf(ModelDirectionLead(SessionID("lead-2"), "Docs lead"))
            picks = emptyList()
            framesOnPinRead = true
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        val notices = mutableListOf<String>()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides object : AppFeedback {
                override fun failure(error: Throwable, operation: Boolean) = false
                override fun notice(message: String): Boolean { notices += message; return true }
            }) {
                PersonaTheme { ModelSwitchAllPage(model) {} }
            }
        }
        val list = rule.onNode(hasScrollToNodeAction())
        list.performScrollToNode(hasTestTag("direction-pin-lead-2"))
        rule.onNodeWithTag("direction-pin-lead-2").performClick()
        list.performScrollToNode(hasTestTag("direction-pin-save"))
        rule.onNodeWithTag("direction-pin-save").performClick()
        rule.waitUntil(5_000) { notices.isNotEmpty() }
        assertEquals(listOf("PUT lead-2 launcher.claude "), hub.pinCalls.map { it.replace("null", "") })
        assertEquals(listOf("Pinned “Docs lead” to Claude Code"), notices)
        list.performScrollToNode(hasTestTag("direction-unpin-lead-2"))
        rule.onNodeWithTag("direction-unpin-lead-2").assertExists()
    }

    @Test fun directionLeadsShowTitlesAndFallBackToShortIdWhenBlank() {
        val namedId = "agy-11112222-3333-4444-5555-666677778888"
        val unnamedId = "agy-a1b2c3d4-0000-4000-8000-000000000001"
        val hub = SwitchAllFakeHub().apply {
            pins = mutableListOf(persona.core.contracts.generated.ModelDirectionPin(SessionID(unnamedId), "launcher.claude", "claude-default"))
            leads = listOf(
                ModelDirectionLead(SessionID(namedId), "Platform supervisor", pinned = false),
                ModelDirectionLead(SessionID(unnamedId), "   ", pinned = true),
            )
            picks = emptyList()
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        val notices = mutableListOf<String>()
        rule.setContent {
            CompositionLocalProvider(LocalAppFeedback provides object : AppFeedback {
                override fun failure(error: Throwable, operation: Boolean) = false
                override fun notice(message: String): Boolean { notices += message; return true }
            }) {
                PersonaTheme { ModelSwitchAllPage(model) {} }
            }
        }
        val list = rule.onNode(hasScrollToNodeAction())
        list.performScrollToNode(hasTestTag("direction-pin-row-$namedId"))
        rule.onNodeWithText("Platform supervisor").assertIsDisplayed()
        list.performScrollToNode(hasTestTag("direction-pin-row-$unnamedId"))
        rule.onNodeWithText("agy-a1b2").assertIsDisplayed()
        rule.onNodeWithTag("direction-unpin-$unnamedId").performClick()
        rule.waitUntil(5_000) { notices.isNotEmpty() }
        assertEquals(listOf("“agy-a1b2” now follows the global defaults"), notices)
    }
}
