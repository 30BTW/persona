package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performScrollToKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.SessionInfo
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.StatusLineState
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions

/**
 * The status sheet and the session overview each read the same header placement (#49623 review).
 * Hiding `core/conversation.context-details` removes the inspect row from both surfaces; the overview passes a
 * null callback to its context section, so the row is neither rendered nor counted.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class ContextDetailsPlacementTest {
    @get:Rule val rule = createComposeRule()

    private val session = Session(
        machineId = "mac",
        sessionId = "s1",
        title = "Review",
        cwd = "/repo/app",
        agent = "claude",
        state = "idle",
        contextTokens = 48_000,
        contextWindow = 200_000,
    )

    private val actions = object : ChatActions {
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun info(session: Session) = SessionInfo(
            sessionId = session.sessionId,
            cwd = "/repo/app",
            model = "claude-opus-5",
            contextTokens = 48_000,
        )
    }

    private fun hiddenState() = UIPlacementEditorState(
        UIPlacementSnapshot(
            UIPlacementLayout(
                baseline = listOf(
                    UIPlacementBucket(
                        UIPlacementScope("global"),
                        persona.core.contracts.generated.UIPlacementRegionID("core/conversation.header"),
                        listOf(
                            UIPlacementEntry(
                                UIPlacementID("core/conversation.context-details"),
                                UIPlacementBinding(hosts = listOf("android")),
                                UIPlacementVisibility.Hidden,
                            ),
                        ),
                    ),
                ),
            ),
            UIPlacementRecommendation(
                "r",
                listOf(
                    UIPlacementBucket(
                        UIPlacementScope("global"),
                        persona.core.contracts.generated.UIPlacementRegionID("core/conversation.header"),
                        listOf(
                            UIPlacementEntry(
                                UIPlacementID("core/conversation.context-details"),
                                UIPlacementBinding(hosts = listOf("android")),
                                UIPlacementVisibility.Hidden,
                            ),
                        ),
                    ),
                ),
            ),
        ),
        UIPlacementAccess.Ready,
    )

    private fun showStatusSheet(state: kotlinx.coroutines.flow.MutableStateFlow<UIPlacementEditorState>) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides state) {
                    val resources = LocalResources.current
                    val scope = rememberCoroutineScope()
                    val recovery = remember { ChatStatusRecovery(resources, null, scope) {} }
                    val callback: (() -> Unit)? = {}
                    ChatStatusSheet(
                        StatusLineState(), session, emptyList(), emptySet(),
                        onAction = null, onDismiss = {}, replacement = null, onOpenReplacement = null,
                        onConnectionDetails = null, terminal = null, recordedDuration = null, notice = null,
                        recovery = recovery, machine = null, draftSaveError = "", readOnly = false,
                        onOpenSession = null, onInspectContext = callback,
                    )
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun hiddenLeafRemovesTheRowFromTheStatusSheetAndRestoresIt() {
        val state = kotlinx.coroutines.flow.MutableStateFlow(hiddenState())
        showStatusSheet(state)
        rule.onNodeWithText("Inspect context").assertDoesNotExist()

        state.value = UIPlacementEditorState(null, UIPlacementAccess.Ready)
        rule.waitForIdle()
        rule.onNodeWithText("Inspect context").assertExists()
    }

    @Test fun hiddenLeafRemovesTheRowFromTheSessionOverviewAndRestoresIt() {
        val state = kotlinx.coroutines.flow.MutableStateFlow(hiddenState())
        val resources = androidx.test.core.app.ApplicationProvider
            .getApplicationContext<android.content.Context>().resources
        val chromeState = ChatChromeState(
            resources, actions, CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate), {}, {},
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides state) {
                    val callback: (() -> Unit)? = {}
                    SessionOverviewSheet(
                        session = session,
                        machine = persona.core.contracts.Machine("mac", "MacBook", online = true),
                        machines = listOf(persona.core.contracts.Machine("mac", "MacBook", online = true)),
                        childRows = emptyList(),
                        state = chromeState,
                        onInspectContext = callback,
                        onDismiss = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("session-overview-list").performScrollToKey("section-context")
        rule.onNodeWithTag("overview-inspect-context").assertDoesNotExist()

        state.value = UIPlacementEditorState(null, UIPlacementAccess.Ready)
        rule.waitForIdle()
        rule.onNodeWithTag("session-overview-list").performScrollToKey("section-context")
        rule.onNodeWithTag("overview-inspect-context").assertExists()
    }
}
