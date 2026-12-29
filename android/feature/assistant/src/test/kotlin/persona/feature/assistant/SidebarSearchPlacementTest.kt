package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion

/**
 * The global sidebar search binds one id to both the wide header icon and the merged footer action (#45619).
 * Hiding removes both drawings while the settings control stays; restoring the native value brings both back.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SidebarSearchPlacementTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val regionId = SecondaryPlacementRegion.SidebarHeader.region.id
    private val searchId = SecondaryAction.SidebarSearch.id

    private fun snapshot(visibility: UIPlacementVisibility): UIPlacementSnapshot {
        val bucket = UIPlacementBucket(
            UIPlacementScope("android:compact"), regionId,
            listOf(UIPlacementEntry(searchId, UIPlacementBinding(hosts = listOf("android")), visibility)),
        )
        return UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r"), baseline = listOf(bucket)),
            UIPlacementRecommendation("rec", listOf(bucket)),
        )
    }

    private fun show(placementState: MutableStateFlow<UIPlacementEditorState>, merged: MergedSidebarContent) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalUIPlacementState provides placementState,
                    LocalWindowLayout provides WindowLayout(regular = false),
                ) {
                    Column {
                        WideSidebarHead(
                            assistantName = "Helper",
                            switcher = null,
                            drawer = true,
                            merged = false,
                            searchInHead = true,
                            onFullSearch = {},
                            onFoldColumn = null,
                        )
                        SidebarDrawerFooter(
                            drawer = true,
                            merged = merged,
                            onNew = {},
                            onFullSearch = {},
                            onSettings = {},
                            settingsCount = 0,
                            settingsDot = false,
                            settingsBadge = null,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun headerAndFooterSearchShareTheHiddenStateAndRestore() {
        val merged = MergedSidebarContent(
            list = { _, _, _, _ -> },
            usage = {},
            agents = emptyList(),
            agentMachines = emptyMap(),
            pinnedAgents = emptySet(),
            onSearchAgent = {},
            agentsInFront = false,
            showKnowledge = false,
        )
        val placementState = MutableStateFlow(
            UIPlacementEditorState(null, UIPlacementAccess.Ready),
        )
        show(placementState, merged)

        rule.onNodeWithContentDescription("Search chats").assertExists()
        rule.onNodeWithContentDescription("Search").assertExists()
        rule.onNodeWithContentDescription("Settings").assertExists()

        placementState.value = UIPlacementEditorState(
            snapshot(UIPlacementVisibility.Hidden), UIPlacementAccess.Ready,
        )
        rule.waitForIdle()

        rule.onNodeWithContentDescription("Search chats").assertDoesNotExist()
        rule.onNodeWithContentDescription("Search").assertDoesNotExist()
        // The sibling settings control is unaffected by hiding search.
        rule.onNodeWithContentDescription("Settings").assertExists()

        placementState.value = UIPlacementEditorState(null, UIPlacementAccess.Ready)
        rule.waitForIdle()

        rule.onNodeWithContentDescription("Search chats").assertExists()
        rule.onNodeWithContentDescription("Search").assertExists()
    }
}
