package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.isPopup
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme
import persona.core.moduleapi.LocalUIPlacementState

/**
 * Hiding the permission-mode entry removes only the button; the `/permissions` command still opens the mode panel
 * through the same menu state (#45619).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class HeaderModePlacementTest {
    @get:Rule val rule = createComposeRule()

    private fun hiddenState(): UIPlacementEditorState {
        val entry = UIPlacementEntry(
            ComposerFixedSlot.PermissionMode.id,
            UIPlacementBinding(hosts = listOf("android")),
            UIPlacementVisibility.Hidden,
        )
        val bucket = UIPlacementBucket(UIPlacementScope("global"), ComposerTool.region.id, listOf(entry))
        return UIPlacementEditorState(
            UIPlacementSnapshot(
                UIPlacementLayout(baseline = listOf(bucket)),
                UIPlacementRecommendation("r", listOf(bucket)),
            ),
            UIPlacementAccess.Ready,
        )
    }

    @Test fun hiddenButtonStillLetsThePermissionsCommandOpenThePanel() {
        val session = Session(
            machineId = "box", sessionId = "s1", title = "Chat", agent = "claude",
            status = "working", cwd = "/srv/app", permissionMode = "default",
        )
        val source = MutableStateFlow(hiddenState())
        var openRequested by mutableStateOf(false)

        rule.setContent {
            PersonaTheme {
                CompositionLocalProvider(LocalUIPlacementState provides source) {
                    val resources = androidx.compose.ui.platform.LocalResources.current
                    val scope = androidx.compose.runtime.rememberCoroutineScope()
                    val actions = object : ChatActions {
                        override suspend fun isMuted(session: Session) = false
                        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult =
                            ChatActionResult.Done
                        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult =
                            ChatActionResult.Done
                    }
                    val chrome = remember { ChatChromeState(resources, actions, scope, {}, {}) }
                    HeaderModeButton(
                        session, chrome, online = true,
                        openRequested = openRequested,
                        onOpenHandled = { openRequested = false },
                        onOverlay = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-mode").assertDoesNotExist()

        openRequested = true
        rule.waitForIdle()
        rule.onNode(isPopup()).assertExists()
    }
}
