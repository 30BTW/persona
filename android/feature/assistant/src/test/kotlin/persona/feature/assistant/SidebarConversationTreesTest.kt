package persona.feature.assistant

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Direction
import persona.core.contracts.DirectionAgent
import persona.core.contracts.DirectionCounts
import persona.core.contracts.DirectionTask
import persona.core.contracts.DirectionTaskState
import persona.core.contracts.DirectionTree
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.LeaderCounts
import persona.core.designsystem.PersonaTheme
import java.time.Instant

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1100dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SidebarConversationTreesTest {
    @get:Rule val compose = createComposeRule()

    private fun chat(id: String, title: String = id, pending: Int = 0) =
        Session(machineId = "hub", sessionId = id, title = title, status = "idle", pendingInteractions = pending)

    private val main = chat("main")
    private val agent = DirectionAgent("workstation", "worker", title = "Research Agent", state = "working")

    @Test fun recentConversationsIgnoreConversationHomesAndRespectLimit() {
        val now = Instant.now()
        val chats = (0..6).map { chat("recent-$it").copy(updatedAt = now.minusSeconds(it.toLong()).toString()) }
        val oldRunning = chats.last()
        val tree = DirectionTree(conversations = listOf(Direction(oldRunning.sessionId, running = true)), conversationHomes = true)
        val snapshot = AssistantSnapshot(mainSession = main.key, conversations = listOf(main) + chats, directionTree = tree)
        assertEquals(chats.take(5), recentConversations(snapshot))
    }

    @Test fun sidebarTreeNodeResolvesOnlyDirectionsNeverOrdinaryConversations() {
        val dir = chat("dir", "Pinned direction")
        val regular = chat("regular", "Weekend planning")
        val dirHome = Direction("dir", tasks = listOf(DirectionTask("t1", "Ship")))
        val conversationHome = Direction("regular", running = true, tasks = listOf(DirectionTask("t2", "Plan")))
        val tree = DirectionTree(
            directions = listOf(dirHome, Direction("main", secretary = true)),
            conversations = listOf(conversationHome),
            conversationHomes = true,
        )
        val groups = ConversationGroups(
            main = main,
            directions = listOf(dir),
            recent = listOf(regular),
            tree = tree,
        )
        assertEquals(dirHome, groups.sidebarTreeNode(dir))
        assertNull(groups.sidebarTreeNode(regular))
    }

    @Test fun narrowDrawerExpandsPinnedDirectionTreeWhileKeepingMainAndUnpinnedCompact() {
        val regular = chat("regular", "Weekend planning")
        val pinned = chat("pinned", "Pinned direction")
        val secretary = Direction(
            "main", secretary = true, running = true, counts = DirectionCounts(needsYou = 1),
            tasks = listOf(DirectionTask("secretary-task", "Prepare the brief", DirectionTaskState.NeedsYou)),
        )
        val pinnedHome = Direction(
            "pinned",
            counts = DirectionCounts(needsYou = 1),
            tasks = listOf(
                DirectionTask("pinned-task", "Pinned delivery", agents = listOf(agent)),
                DirectionTask("pinned-planned", "Draft checklist", DirectionTaskState.Planned),
                DirectionTask("pinned-review", "Verify rollout", DirectionTaskState.Review, agents = listOf(agent)),
            ),
        )
        val conversation = Direction(
            "regular", running = true,
            counts = DirectionCounts(needsYou = 2, review = 1, userCheck = 1),
            tasks = listOf(DirectionTask("research-task", "Research a route", agents = listOf(agent))),
            sessions = listOf(agent),
        )
        val tree = DirectionTree(listOf(pinnedHome, secretary), listOf(conversation), conversationHomes = true)
        assertTrue(directionLines(pinnedHome, emptySet()).first() is DirectionLine.Task)

        var openedAgent: SessionKey? = null
        var openedTask: String? = null
        var openedChat: SessionKey? = null
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("sidebar-tree-shot")) {
                    AssistantDrawer(
                        query = "", onQuery = {},
                        groups = ConversationGroups(
                            main = main,
                            directions = listOf(pinned),
                            recent = listOf(regular),
                            counts = mapOf("pinned" to LeaderCounts(needsYou = 1, running = true)),
                            tree = tree,
                        ),
                        active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = { openedChat = it },
                        onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                        onOpenTodo = { openedTask = it }, onOpenAgent = { openedAgent = it },
                    )
                }
            }
        }
        // Main chat stays in the compact header shortcut with no tree disclosure or progress ring.
        compose.onNodeWithTag("sidebar-header-main").assertExists()
        compose.onNodeWithTag("sidebar-main-progress", useUnmergedTree = true).assertDoesNotExist()
        compose.onNodeWithContentDescription("To-dos of Main chat").assertDoesNotExist()

        // Unpinned ordinary conversation stays a compact single-line row with no disclosure or conversation-home counts.
        compose.onNodeWithContentDescription("To-dos of Weekend planning").assertDoesNotExist()
        compose.onNodeWithText("2 need you · 1 to verify", useUnmergedTree = true).assertDoesNotExist()
        compose.onNodeWithText("Weekend planning").performClick()
        assertEquals(regular.key, openedChat)

        // Pinned direction still expands to its tasks and agents, keeping counts intact.
        // Tapping a task row with an active Agent opens that Agent directly; tasks with no Agent or in Review open the task.
        compose.onNodeWithText("1 need you", useUnmergedTree = true).assertExists()
        compose.onNodeWithContentDescription("To-dos of Pinned direction").performClick()
        compose.onNodeWithText("Pinned delivery").assertExists()
        compose.onNodeWithText("Pinned delivery").performClick()
        assertEquals(agent.openKey, openedAgent)
        assertNull(openedTask)
        openedAgent = null

        compose.onNodeWithText("Draft checklist").performClick()
        assertEquals("pinned-planned", openedTask)
        assertNull(openedAgent)
        openedTask = null

        compose.onNodeWithText("Verify rollout").performClick()
        assertEquals("pinned-review", openedTask)
        assertNull(openedAgent)
        openedTask = null

        compose.onNodeWithContentDescription("Agents of Pinned delivery").performClick()
        compose.onNodeWithText("Research Agent").performClick()
        assertEquals(agent.openKey, openedAgent)
    }

    @Test fun primaryDirectionTaskAgentPicksMostUrgentLaunchableAgentAndSkipsReview() {
        val idle = DirectionAgent("workstation", "idle-worker", title = "Idle", state = "idle")
        val working = DirectionAgent("workstation", "work-worker", title = "Working", state = "working")
        val waiting = DirectionAgent("workstation", "wait-worker", title = "Waiting", state = "needs_you")
        val blank = DirectionAgent("", "", title = "Blank", state = "needs_you")

        val multi = DirectionTask("t-multi", "Multi agent", DirectionTaskState.Working, listOf(blank, idle, working, waiting))
        assertEquals(waiting.openKey, primaryDirectionTaskAgent(multi)?.openKey)

        val review = DirectionTask("t-review", "Personal check", DirectionTaskState.Review, listOf(working))
        assertNull(primaryDirectionTaskAgent(review))

        val empty = DirectionTask("t-empty", "Planned work", DirectionTaskState.Planned)
        assertNull(primaryDirectionTaskAgent(empty))
    }
}
