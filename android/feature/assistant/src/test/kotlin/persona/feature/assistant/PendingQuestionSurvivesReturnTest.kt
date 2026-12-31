package persona.feature.assistant

import android.app.Application
import android.view.accessibility.AccessibilityManager
import android.view.accessibility.AccessibilityNodeInfo
import androidx.activity.ComponentActivity
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.ViewRootForTest
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import dagger.hilt.internal.GeneratedComponent
import dagger.hilt.internal.GeneratedComponentManager
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.SessionRenamer
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import persona.feature.chat.ChatChromeBindings
import persona.feature.chat.ChatRenameServices
import persona.feature.chat.ChatRenderStyle
import persona.feature.chat.ChatScreen
import persona.feature.chat.RequestDraftStore
import persona.feature.chat.RequestEditorServices

/**
 * Entering the main chat never answers its pending question (#50669). The real home and chat pages, in Chinese: there the
 * card's Skip reads as the word the accessibility services that dismiss start-up ads look for, and they press it unasked.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w400dp-h900dp-xhdpi", application = PendingQuestionApplication::class)
class PendingQuestionSurvivesReturnTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val main = Session("mac", "main", title = "Main", assistant = true)
    private val direction = Session("mac", "growth", title = "Growth", assistant = true)
    private val question = Interaction("q", "mac", "main", kind = "question", toolName = "ask_user", canCancel = true,
        questions = listOf(Question("Publish the draft?", options = listOf(QuestionOption("Publish"), QuestionOption("Wait")))))
    private val hub = PendingQuestionHub(listOf(main, direction), question)
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    @Before fun setup() = AssistantManagerChoice.choose("hub", null, "assistant")
    @After fun cleanup() = AssistantManagerChoice.reset()

    @Composable
    private fun Chat(session: SessionKey, requestId: String? = null) = ChatScreen(session, hub, hub, hub.interactions, hub.rows, onBack = {},
        chrome = ChatChromeBindings(requestId = requestId), renderStyle = ChatRenderStyle.Assistant, embedded = true, showTopBar = false)

    private fun openDirection() {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalManagerRoster provides ManagerRoster(listOf(
                    HubManager("assistant", "Helper", online = true, isDefault = true),
                ), "assistant")) {
                    AssistantScreen(navigator, hub, hub, { direction.key }, composerService = null, mainConversationSender = hub,
                        requestedSession = direction.key, chatContent = { Chat(it) })
                }
            }
        }
        rule.waitForIdle()
    }

    private fun backToMain() {
        rule.onNodeWithTag("assistant-identity-back-main").performClick()
        rule.waitForIdle()
    }

    private fun settle() {
        rule.mainClock.advanceTimeBy(3_000)
        rule.waitForIdle()
    }

    private val skip get() = rule.onNodeWithText("跳过") // i18n-ignore

    /** As an accessibility service presses a control: through the window's own node provider, with no touch. */
    private fun SemanticsNodeInteraction.pressByService() {
        val node = fetchSemanticsNode()
        val view = (node.root as ViewRootForTest).view
        rule.runOnUiThread { view.accessibilityNodeProvider.performAction(node.id, AccessibilityNodeInfo.ACTION_CLICK, null) }
        rule.waitForIdle()
    }

    private fun assertOnlyTheOwnersTapCancels() {
        skip.assertIsDisplayed()
        assertEquals(emptyList<Resolution>(), hub.resolved)
        skip.performTouchInput { click() }
        rule.waitForIdle()
        assertEquals(listOf(Resolution(cancel = true)), hub.resolved)
    }

    @Test fun returningFromADirectionSendsNothing() {
        openDirection()
        backToMain()
        settle()
        assertOnlyTheOwnersTapCancels()
    }

    @Test fun openingFromTheNotificationSendsNothing() {
        rule.setContent { PersonaTheme(reduceMotion = true) { Chat(main.key, requestId = question.id) } }
        rule.waitForIdle()
        settle()
        assertOnlyTheOwnersTapCancels()
    }

    @Test fun aServicePressingSkipOnReturnDoesNotCancelTheQuestion() {
        openDirection()
        backToMain()
        skip.pressByService()
        assertEquals(emptyList<Resolution>(), hub.resolved)
        settle()
        skip.pressByService()
        assertEquals(emptyList<Resolution>(), hub.resolved)
        // Once the card has settled the press may be the owner's switch or voice control: it is asked about, not refused.
        rule.onNodeWithText("取消").performClick() // i18n-ignore
        rule.waitForIdle()
        assertOnlyTheOwnersTapCancels()
    }

    @Test fun aScreenReadersDoubleTapStillCancels() {
        shadowOf(rule.activity.getSystemService(AccessibilityManager::class.java)).setTouchExplorationEnabled(true)
        openDirection()
        backToMain()
        skip.pressByService()
        assertEquals(listOf(Resolution(cancel = true)), hub.resolved)
    }
}

private class PendingQuestionHub(sessions: List<Session>, question: Interaction) :
    AssistantRepository, MessageSender, MainConversationSender, ChatRepository {
    val resolved = mutableListOf<Resolution>()
    val interactions = object : InteractionCenter {
        override val pending = MutableStateFlow(listOf(question))
        override suspend fun refresh() = Unit
        override suspend fun resolve(id: String, resolution: Resolution) {
            assertEquals(question.id, id)
            resolved += resolution
            pending.value = emptyList()
        }
    }
    val rows = object : SessionsRepository {
        override val machines = MutableStateFlow(listOf(Machine("mac", name = "MacBook", online = true)))
        override val sessions = MutableStateFlow(sessions)
        override suspend fun refresh() = Unit
    }
    override val assistant = MutableStateFlow(AssistantSnapshot(mainSession = sessions.first().key, conversations = sessions,
        leaders = listOf(sessions.last().sessionId)))
    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    override suspend fun refresh() = Unit
    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
    override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
    override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(loading = false))
    override suspend fun loadOlder(session: SessionKey) = Unit
    override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int) = emptyList<Item>()
}

/** The card's editor and the chat page read these from the app. */
class PendingQuestionApplication : Application(), GeneratedComponentManager<Any> {
    private val hub = PendingQuestionHub(listOf(Session("mac", "main")), Interaction("unused"))
    private val component = object : RequestEditorServices, ChatRenameServices, GeneratedComponent {
        private val drafts by lazy { RequestDraftStore(this@PendingQuestionApplication, hub, hub.interactions) }
        override fun requestDrafts() = drafts
        override fun chats() = hub
        override fun sessionRenamer() = object : SessionRenamer {
            override fun project(source: Flow<List<Session>>) = source
            override suspend fun rename(session: Session, title: String?, tabName: String?) = false
        }
    }

    override fun generatedComponent(): Any = component
}
