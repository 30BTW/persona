package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.SpaceMd
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementFormFactor

/**
 * The space-edit-readme leaf gates both the Spaces menu row and the SPACE.md card button, matching
 * Web's showCardEdit semantics (#45619).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class SpaceEditPlacementTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val region = SecondaryPlacementRegion.SpacesActions
    private val id: UIPlacementID = SecondaryAction.SpaceEditReadme.id

    @Test fun cardEditButtonFollowsOnEditPresence() {
        var clicked = 0
        rule.setContent {
            PersonaTheme {
                SpaceHome(
                    track = null,
                    slug = "home",
                    chats = null,
                    loadFailed = false,
                    api = null,
                    latestMd = SpaceMd(content = "# Home", state = ""),
                    contentPadding = PaddingValues(0.dp),
                    onOpen = {},
                    onCopy = {},
                    onEdit = { clicked++ },
                )
            }
        }
        rule.onNodeWithText("Edit").assertExists()
        rule.onNodeWithText("Edit").performClick()
        rule.waitForIdle()
        assertEquals(1, clicked)
    }

    @Test fun cardEditButtonIsAbsentWithoutAnEditCallback() {
        rule.setContent {
            PersonaTheme {
                SpaceHome(
                    track = null,
                    slug = "home",
                    chats = null,
                    loadFailed = false,
                    api = null,
                    latestMd = SpaceMd(content = "# Home", state = ""),
                    contentPadding = PaddingValues(0.dp),
                    onOpen = {},
                    onCopy = {},
                    onEdit = null,
                )
            }
        }
        rule.onNodeWithText("Edit").assertDoesNotExist()
    }

    @Test fun hiddenLeafHidesTheSharedPredicateUntilRestored() {
        val compact = UIPlacementFormFactor.Compact
        fun placement(snapshot: UIPlacementSnapshot?) =
            SecondaryPlacement(snapshot, compact, region)

        assertTrue(placement(null).shown(SecondaryAction.SpaceEditReadme))

        val hiddenBucket = UIPlacementBucket(
            UIPlacementScope("global"), region.region.id,
            entries = listOf(
                UIPlacementEntry(id, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden),
            ),
        )
        val hidden = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r"), baseline = listOf(hiddenBucket)),
            UIPlacementRecommendation("d", listOf(hiddenBucket)),
        )
        assertFalse(placement(hidden).shown(SecondaryAction.SpaceEditReadme))

        val restored = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r2")),
            UIPlacementRecommendation("d2", emptyList()),
        )
        assertTrue(placement(restored).shown(SecondaryAction.SpaceEditReadme))
    }

    @Test fun assistantScreenReadsTheLeafForBothMenuAndCard() {
        val source = java.io.File("src/main/kotlin/persona/feature/assistant/AssistantScreen.kt").readText()
        val reads = Regex("spacesPlacement\\.shown\\(SecondaryAction\\.SpaceEditReadme\\)").findAll(source).count()
        assertTrue("expected menu + card read sites, found $reads", reads >= 2)
    }
}
