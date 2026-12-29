package persona.feature.chat

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot

/** The cards passed up to the owner from another Persona conversation reach the main chat's pager and its tray. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class PassedUpCardChatPageTest {
    @get:Rule val rule = createComposeRule()

    private fun conversation(id: String, title: String) =
        Session(machineId = "hub", sessionId = id, title = title, status = "idle", state = "idle", assistant = true)

    private val sessions = listOf(conversation("main", "Persona"), conversation("trip", "Trip"))
    private val up = Delegate(reason = "Only the owner knows.")
    private val pending = listOf(
        Interaction("trip-card", "hub", "trip", kind = "question", delegate = up, createdAt = "2026-11-10T08:00:00Z"),
        // a direction whose row this phone has not read yet
        Interaction("garden-card", "hub", "garden", sessionTitle = "Garden", kind = "question", delegate = up, createdAt = "2026-11-10T08:01:00Z"),
        Interaction("held", "hub", "garden", kind = "permission", delegating = true, createdAt = "2026-11-10T08:02:00Z"),
        Interaction("asked-there", "hub", "trip", kind = "question", createdAt = "2026-11-10T08:03:00Z"),
    )

    private fun page(id: String): ChatPageRequests {
        lateinit var captured: ChatPageRequests
        rule.setContent {
            captured = rememberChatPageRequests(
                key = SessionKey("hub", id),
                chrome = ChatChromeBindings(mainConversation = "main", leaderConversations = setOf("garden")),
                renderStyle = ChatRenderStyle.Assistant,
                composerService = null,
                snapshot = ChatSnapshot(items = emptyList(), loading = false),
                sessionList = sessions,
                machines = emptyList(),
                allRequests = pending,
                allMessages = emptyList(),
                session = sessions.first { it.sessionId == id },
            )
        }
        rule.waitForIdle()
        return captured
    }

    @Test fun theMainChatAnswersThem() {
        val got = page("main")
        assertEquals(setOf("trip", "garden"), got.passedUpFrom)
        assertEquals(listOf("trip-card" to "Trip", "garden-card" to "Garden"), got.decisions.map { it.id to it.title })
    }

    @Test fun anotherConversationKeepsOnlyItsOwn() {
        val got = page("trip")
        assertEquals(emptySet<String>(), got.passedUpFrom)
        assertEquals(listOf("trip-card", "asked-there"), got.decisions.map { it.id })
    }
}
