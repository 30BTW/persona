package persona.feature.agents

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.designsystem.JAction
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentSession

/** Verifies Share conversation is first in an Agent's More menu (#26554, DESIGN_SYSTEM.md §4.9). */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class AgentSessionShareMenuTest {
    @get:Rule val rule = createComposeRule()

    @Test fun shareConversationIsFirstInLiveAndStoppedAgentMenus() {
        val liveSession = Session(
            machineId = "mac",
            sessionId = "s1",
            title = "Release work",
            status = "idle",
            paneId = "w1:p1",
            manager = "assistant",
        )
        val stoppedSession = liveSession.copy(sessionId = "s2", status = "ended", paneId = null)
        var liveItems: List<JAction> = emptyList()
        var stoppedItems: List<JAction> = emptyList()
        var shared = false

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                liveItems = AgentSessionMenuItems(
                    row = AgentSession(liveSession),
                    pinned = false,
                    muted = false,
                    busy = false,
                    onOpen = {},
                    onPin = {},
                    onMute = {},
                    onRead = {},
                    onRename = {},
                    onStopLoop = {},
                    onHandoff = {},
                    onClose = {},
                    onShare = { shared = true },
                )
                stoppedItems = agentStoppedSessionMenuItems(
                    row = AgentSession(stoppedSession),
                    shareAction = { shared = true },
                    hubOnline = true,
                    forkOnline = true,
                    busy = false,
                    takeoverActions = emptyList(),
                    forkAction = null,
                    archiveAction = null,
                    showDelete = false,
                    onOpen = {},
                    onDelete = {},
                )
            }
        }
        rule.waitForIdle()
        assertEquals("Share conversation", liveItems.first().label)
        assertTrue(liveItems.first().enabled)
        assertEquals("Share conversation", stoppedItems.first().label)
        liveItems.first().onClick()
        assertTrue(shared)
    }
}
