package persona.feature.assistant

import android.content.Context
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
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
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSnapshot
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import java.io.File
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

    @Test fun pendingDeduplicatesMirrorsAndTasksAcrossHomesAndCountsUserCheckOnce() {
        val ownTaskAgent = DirectionAgent("hub", "asking", title = "Agent waiting")
        val secretary = Direction("main", secretary = true, running = true,
            counts = DirectionCounts(needsYou = 1, stuck = 2, review = 3, userCheck = 1),
            tasks = listOf(DirectionTask("own-task", state = DirectionTaskState.NeedsYou, agents = listOf(ownTaskAgent))),
            sessions = listOf(DirectionAgent("hub", "filed-agent")))
        val ordinary = Direction("ordinary", tasks = listOf(DirectionTask("separately-owned", agents = listOf(agent))))
        val direct = Interaction("direct", "hub", "main", kind = "question")
        val requests = listOf(
            direct, direct.copy(id = "mirror", mirrorOf = "direct"),
            Interaction("task-ask", "hub", "asking", foldedUnder = "main", kind = "question"),
            Interaction("task-ask-mirror", "hub", "main", kind = "question", mirrorOf = "task-ask"),
            Interaction("filed-ask", "hub", "filed-agent", foldedUnder = "main", kind = "question"),
            Interaction("ordinary-ask", "workstation", "worker", foldedUnder = "main",
                foldedUnderMachineId = "hub", kind = "question"),
        )
        val activity = mainSidebarActivity(chat("main", pending = 99), main.key, secretary, listOf(ordinary), requests)
        assertEquals(MainSidebarActivity(running = true, needsYou = 3, stuck = 2, review = 2, userCheck = 1), activity)
        assertEquals(8, activity.pending)
        assertEquals(3, mainSidebarActivity(chat("main", pending = 3), main.key, secretary, emptyList(), emptyList()).needsYou)
    }

    @Test fun conversationCountsLabelShowsDeferredNeutrallyWithoutJoiningNeedsYou() {
        val resources = ApplicationProvider.getApplicationContext<Context>().resources
        val onlyDeferred = conversationCountsParts(Direction("only-deferred", counts = DirectionCounts(canWait = 2)), resources)
        assertEquals(null, onlyDeferred.urgent)
        assertEquals("2 deferred", onlyDeferred.deferred)
        assertEquals("2 deferred", onlyDeferred.combined)
        val mixed = conversationCountsParts(Direction("mixed", counts = DirectionCounts(needsYou = 1, canWait = 2)), resources)
        assertEquals("1 need you", mixed.urgent)
        assertEquals("2 deferred", mixed.deferred)
        assertEquals("1 need you · 2 deferred", mixed.combined)
        assertEquals("1 to verify", conversationCountsParts(
            Direction("verify", counts = DirectionCounts(review = 1, userCheck = 1, canWait = 2)), resources).urgent)
        assertEquals("2 deferred",
            conversationCountsLabel(Direction("only-deferred", counts = DirectionCounts(canWait = 2)), resources))
        assertEquals("1 need you · 2 deferred",
            conversationCountsLabel(Direction("mixed", counts = DirectionCounts(needsYou = 1, canWait = 2)), resources))
        assertEquals("1 to verify · 2 deferred",
            conversationCountsLabel(Direction("verify", counts = DirectionCounts(review = 1, userCheck = 1, canWait = 2)), resources))
        assertNull(conversationCountsLabel(Direction("quiet"), resources))
        assertNull(conversationCountsLabel(null, resources))
    }

    @Test fun mainSidebarActivityKeepsDeferredOutOfPending() {
        val deferredOnly = Direction("main", secretary = true, counts = DirectionCounts(canWait = 2))
        val only = mainSidebarActivity(main, main.key, deferredOnly, emptyList(), emptyList())
        assertEquals(0, only.pending)
        assertEquals(2, only.canWait)
        assertEquals(MainSidebarActivity(running = false, needsYou = 0, stuck = 0, review = 0, userCheck = 0, canWait = 2), only)

        val mixed = Direction("main", secretary = true, counts = DirectionCounts(needsYou = 1, canWait = 2))
        val both = mainSidebarActivity(main, main.key, mixed, emptyList(), emptyList())
        assertEquals(1, both.pending)
        assertEquals(2, both.canWait)
        assertEquals(MainSidebarActivity(running = false, needsYou = 1, stuck = 0, review = 0, userCheck = 0, canWait = 2), both)
    }

    @Test fun mainSidebarPendingLabelSpeaksUrgentOnlyAndDeferredIsSeparate() {
        val only = MainSidebarActivity(running = false, needsYou = 0, stuck = 0, review = 0, userCheck = 0, canWait = 2)
        val both = MainSidebarActivity(running = false, needsYou = 1, stuck = 0, review = 0, userCheck = 0, canWait = 2)
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                Column {
                    Text("only-pending=" + only.pendingLabel())
                    Text("only-deferred=" + only.deferredLabel())
                    Text("both-pending=" + both.pendingLabel())
                    Text("both-deferred=" + both.deferredLabel())
                }
            }
        }
        compose.onNodeWithText("only-pending=").assertExists()
        compose.onNodeWithText("only-deferred=2 deferred").assertExists()
        compose.onNodeWithText("both-pending=1 need you").assertExists()
        compose.onNodeWithText("both-deferred=2 deferred").assertExists()
    }

    @Test fun drawerMainRowShowsDeferredCountNeutrallyEvenWhenPendingIsZero() {
        val secretary = Direction("main", secretary = true, counts = DirectionCounts(canWait = 2))
        val tree = DirectionTree(directions = listOf(secretary), conversationHomes = true)
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                AssistantDrawer(
                    query = "", onQuery = {},
                    groups = ConversationGroups(main = main, tree = tree, conversationTreeEnabled = true),
                    active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = {},
                    onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                    onOpenTodo = {}, onOpenAgent = {},
                )
            }
        }
        compose.onNodeWithText("2 deferred", useUnmergedTree = true).assertExists()
        compose.onNodeWithContentDescription("2 deferred", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun drawerMainRowShowsMixedNeedsYouAndDeferredWithoutAddingThem() {
        val secretary = Direction("main", secretary = true, counts = DirectionCounts(needsYou = 1, canWait = 2))
        val tree = DirectionTree(directions = listOf(secretary), conversationHomes = true)
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                AssistantDrawer(
                    query = "", onQuery = {},
                    groups = ConversationGroups(main = main, tree = tree, conversationTreeEnabled = true),
                    active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = {},
                    onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                    onOpenTodo = {}, onOpenAgent = {},
                )
            }
        }
        // The urgent badge speaks pending only; the sibling neutral text is the one place deferred is spoken.
        compose.onNodeWithContentDescription("1 need you", useUnmergedTree = true).assertExists()
        compose.onNodeWithContentDescription("1 need you · 2 deferred", useUnmergedTree = true).assertDoesNotExist()
        compose.onNodeWithContentDescription("2 deferred", useUnmergedTree = true).assertDoesNotExist()
        compose.onAllNodesWithText("2 deferred", useUnmergedTree = true).assertCountEquals(1)
        compose.onNodeWithText("2 deferred", useUnmergedTree = true).assertExists()
    }

    @Test fun narrowDrawerRendersDeferredHintInNeutralInk3NotUrgentColor() {
        val deferredOnly = chat("deferred-only", "Deferred only")
        val mixed = chat("mixed", "Mixed counts")
        val tree = DirectionTree(
            conversations = listOf(
                Direction("deferred-only", counts = DirectionCounts(canWait = 2)),
                Direction("mixed", counts = DirectionCounts(needsYou = 1, canWait = 3)),
            ),
            conversationHomes = true,
        )
        var ink3 = Color.Unspecified
        var urgent = Color.Unspecified
        var background = Color.Unspecified
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                ink3 = PersonaTheme.palette.ink3
                urgent = PersonaTheme.palette.status(Status.NeedsYou).text
                background = PersonaTheme.palette.background
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("sidebar-tree-shot")) {
                    AssistantDrawer(
                        query = "", onQuery = {},
                        groups = ConversationGroups(
                            main = main,
                            recent = listOf(deferredOnly, mixed),
                            tree = tree,
                            conversationTreeEnabled = true,
                        ),
                        active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = {},
                        onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                        onOpenTodo = {}, onOpenAgent = {},
                    )
                }
            }
        }
        val deferredOnlyHint = compose.onNodeWithText("2 deferred", useUnmergedTree = true)
        deferredOnlyHint.assertExists()
        val mixedDeferredHint = compose.onNodeWithText("3 deferred", useUnmergedTree = true)
        mixedDeferredHint.assertExists()
        val urgentHint = compose.onNodeWithText("1 need you", useUnmergedTree = true)
        urgentHint.assertExists()

        val ink3Rendered = over(ink3, background)
        val urgentRendered = over(urgent, background)
        val deferredOnlyInk3 = closestColorDistance(deferredOnlyHint, ink3Rendered)
        val deferredOnlyUrgent = closestColorDistance(deferredOnlyHint, urgentRendered)
        assertTrue(
            "deferred-only hint must use neutral ink3 (ink3=$deferredOnlyInk3, urgent=$deferredOnlyUrgent)",
            deferredOnlyInk3 < 0.1f && deferredOnlyInk3 < deferredOnlyUrgent,
        )
        val mixedDeferredInk3 = closestColorDistance(mixedDeferredHint, ink3Rendered)
        val mixedDeferredUrgent = closestColorDistance(mixedDeferredHint, urgentRendered)
        assertTrue(
            "mixed deferred hint must use neutral ink3 (ink3=$mixedDeferredInk3, urgent=$mixedDeferredUrgent)",
            mixedDeferredInk3 < 0.1f && mixedDeferredInk3 < mixedDeferredUrgent,
        )
        val urgentToUrgent = closestColorDistance(urgentHint, urgentRendered)
        val urgentToInk3 = closestColorDistance(urgentHint, ink3Rendered)
        assertTrue(
            "urgent hint keeps the needs-you colour (urgent=$urgentToUrgent, ink3=$urgentToInk3)",
            urgentToUrgent < 0.1f && urgentToUrgent < urgentToInk3,
        )
    }

    /** [color] composited over an opaque [background], as text with alpha renders. */
    private fun over(color: Color, background: Color): Color {
        val alpha = color.alpha
        return Color(
            red = color.red * alpha + background.red * (1f - alpha),
            green = color.green * alpha + background.green * (1f - alpha),
            blue = color.blue * alpha + background.blue * (1f - alpha),
            alpha = 1f,
        )
    }

    /** Smallest RGB channel-sum distance from any pixel of [node] to [target]. */
    private fun closestColorDistance(node: SemanticsNodeInteraction, target: Color): Float {
        val bitmap = node.captureToImage().asAndroidBitmap()
        var best = Float.MAX_VALUE
        for (y in 0 until bitmap.height) {
            for (x in 0 until bitmap.width) {
                val pixel = Color(bitmap.getPixel(x, y))
                val distance = kotlin.math.abs(pixel.red - target.red) +
                    kotlin.math.abs(pixel.green - target.green) +
                    kotlin.math.abs(pixel.blue - target.blue)
                if (distance < best) best = distance
            }
        }
        return best
    }

    @Test fun runningConversationStaysInRecentOnlyWhileOptedInAndPreservesOrder() {
        val now = Instant.now()
        val chats = (0..6).map { chat("recent-$it").copy(updatedAt = now.minusSeconds(it.toLong()).toString()) }
        val oldRunning = chats.last()
        val tree = DirectionTree(conversations = listOf(Direction(oldRunning.sessionId, running = true)), conversationHomes = true)
        val snapshot = AssistantSnapshot(mainSession = main.key, conversations = listOf(main) + chats, directionTree = tree)
        assertEquals(chats.take(5), recentConversations(snapshot))
        assertEquals(chats.take(5) + oldRunning, recentConversations(snapshot, conversationTreeEnabled = true))
        assertEquals(chats.take(5), recentConversations(snapshot.copy(
            directionTree = tree.copy(conversationHomes = false)), conversationTreeEnabled = true))
    }

    @Test fun narrowDrawerTogglesLiveAndOpensBothTheSingleAgentAndItsBackingTask() {
        val regular = chat("regular", "Weekend planning")
        val pinned = chat("pinned", "Pinned chat")
        val secretary = Direction("main", secretary = true, running = true, counts = DirectionCounts(needsYou = 1),
            tasks = listOf(DirectionTask("secretary-task", "Prepare the brief", DirectionTaskState.NeedsYou)))
        val pinnedHome = Direction("pinned", tasks = listOf(DirectionTask("pinned-task", "Pinned delivery")))
        val conversation = Direction("regular", running = true,
            tasks = listOf(DirectionTask("research-task", "Research a route", agents = listOf(agent))), sessions = listOf(agent))
        val tree = DirectionTree(listOf(pinnedHome, secretary), listOf(conversation), conversationHomes = true)
        assertEquals(1, directionLines(conversation, emptySet(), SidebarTreeMode.Conversation).size)
        assertTrue(directionLines(conversation, emptySet(), SidebarTreeMode.Main).first() is DirectionLine.Task)
        val withNestedAgent = conversation.copy(tasks = listOf(conversation.tasks.single().copy(
            agents = listOf(agent.copy(children = listOf(DirectionAgent("workstation", "helper")))),
        )))
        assertTrue(directionLines(withNestedAgent, emptySet(), SidebarTreeMode.Conversation).first() is DirectionLine.Task)

        var enabled by mutableStateOf(false)
        var dark by mutableStateOf(false)
        var openedAgent: SessionKey? = null
        var openedTask: String? = null
        var openedChat: SessionKey? = null
        compose.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("sidebar-tree-shot")) {
                    AssistantDrawer(
                        query = "", onQuery = {},
                        groups = ConversationGroups(main, directions = listOf(pinned), recent = listOf(regular), tree = tree,
                            conversationTreeEnabled = enabled),
                        active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = { openedChat = it },
                        onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                        onOpenTodo = { openedTask = it }, onOpenAgent = { openedAgent = it },
                    )
                }
            }
        }
        compose.onNodeWithTag("sidebar-header-main").assertExists()
        compose.onNodeWithContentDescription("To-dos of Pinned chat").performClick()
        compose.onNodeWithText("Pinned delivery").assertExists()
        compose.onNodeWithContentDescription("To-dos of Weekend planning").assertDoesNotExist()

        compose.runOnIdle { enabled = true }
        compose.onNodeWithTag("sidebar-header-main").assertDoesNotExist()
        compose.onNodeWithTag("sidebar-main-progress", useUnmergedTree = true).assertExists()
        compose.onNodeWithContentDescription("1 need you", useUnmergedTree = true).assertExists()
        compose.onNodeWithContentDescription("To-dos of Main chat").performClick()
        compose.onNodeWithText("Prepare the brief").assertExists()
        compose.onNodeWithContentDescription("To-dos of Weekend planning").performClick()
        compose.onNodeWithText("Research Agent").performClick()
        compose.onNodeWithContentDescription("Open task Research a route").performClick()
        compose.onNodeWithText("Weekend planning").performClick()
        assertEquals(agent.openKey, openedAgent)
        assertEquals("research-task", openedTask)
        assertEquals(regular.key, openedChat)
        compose.onNodeWithText("Pinned delivery").assertExists()
        capture("light")
        compose.runOnIdle { dark = true }
        capture("dark")

        compose.runOnIdle { enabled = false }
        compose.onNodeWithTag("sidebar-header-main").assertExists()
        compose.onNodeWithTag("sidebar-main-progress", useUnmergedTree = true).assertDoesNotExist()
        compose.onNodeWithText("Research Agent").assertDoesNotExist()
        compose.onNodeWithText("Pinned delivery").assertExists()
    }

    @Test fun ordinaryConversationRowShowsAttentionCountsConsistentWithWebAndApple() {
        val regular = chat("regular", "Weekend planning")
        val pinnedAgent = DirectionAgent("workstation", "pinned-chat", title = "Pinned chat", state = "needs_you", assistant = true)
        val looseWaiting = DirectionAgent("workstation", "loose-agent", title = "Loose agent", state = "needs_you")
        val taskWaiting = DirectionAgent("workstation", "task-agent", title = "Task agent", state = "needs_you")
        val conversation = Direction(
            id = "regular",
            running = true,
            counts = DirectionCounts(needsYou = 1, review = 2, userCheck = 1),
            tasks = listOf(DirectionTask("t-need", "Confirm flights", DirectionTaskState.NeedsYou, agents = listOf(taskWaiting))),
            sessions = listOf(taskWaiting, looseWaiting, pinnedAgent),
        )
        val tree = DirectionTree(
            directions = listOf(Direction("main", secretary = true)),
            conversations = listOf(conversation),
            conversationHomes = true,
        )
        val pinnedChat = Session(machineId = "workstation", sessionId = "pinned-chat", title = "Pinned chat", status = "idle")
        var enabled by mutableStateOf(true)
        compose.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                AssistantDrawer(
                    query = "", onQuery = {},
                    groups = ConversationGroups(
                        main = main,
                        pinned = listOf(pinnedChat),
                        recent = listOf(regular),
                        tree = tree,
                        conversationTreeEnabled = enabled,
                    ),
                    active = null, hasMain = true, onEnd = null, onMain = {}, onOpen = {},
                    onInfo = {}, onNew = {}, onSettings = {}, onInbox = {}, onCopy = {},
                    onOpenTodo = {}, onOpenAgent = {},
                )
            }
        }
        // Matches Web conversationDirectionCounts & Apple countsWithLooseRequests:
        // counts.needsYou (1) + looseWaiting (1) + pinnedAgent (1) = 3 need you (taskWaiting deduplicated) + 1 to verify.
        compose.onNodeWithText("3 need you · 1 to verify", useUnmergedTree = true).assertExists()

        compose.runOnIdle { enabled = false }
        compose.onNodeWithText("3 need you · 1 to verify", useUnmergedTree = true).assertDoesNotExist()
    }

    private fun capture(theme: String) {
        val output = System.getenv("PERSONA_SIDEBAR_SHOTS")?.let(::File) ?: return
        output.mkdirs()
        File(output, "drawer-conversation-tree-$theme.png").outputStream().use {
            compose.onNodeWithTag("sidebar-tree-shot").captureToImage().asAndroidBitmap()
                .compress(Bitmap.CompressFormat.PNG, 100, it)
        }
    }
}
