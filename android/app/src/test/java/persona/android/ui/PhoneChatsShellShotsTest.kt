package persona.android.ui

import android.app.Application
import android.content.ComponentName
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ActivityScenario
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JHue
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.navigation.PhoneBarOrder
import persona.core.domain.navigation.PhoneChatScope
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.test.performTouchInput
import persona.android.navigation.ShellPosition
import persona.android.navigation.SidebarPageRoots
import persona.android.navigation.SidebarRootHosts
import persona.core.contracts.SessionKey
import persona.core.navigation.AgentsRoute
import persona.core.navigation.AppTab
import persona.core.navigation.AssistantRoute
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.CoreTasksRoute
import persona.core.navigation.InboxRoute
import persona.core.navigation.KnowledgeRoute
import persona.core.navigation.OverviewRoute
import persona.feature.assistant.PhoneChatResumeController
import persona.feature.assistant.PhoneChatResumeStore

/**
 * Verifies the compact-phone **Chats first** transactional More editor, bottom shortcut bar, TalkBack semantics,
 * and light/dark Robolectric native screenshots (#49077).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
class PhoneChatsShellShotsTest {
    @get:Rule val rule = createEmptyComposeRule()

    private fun outDir(): File = File("build/phone-chats-shots").also { it.mkdirs() }

    private fun sampleCatalog(scope: PhoneChatScope, saved: List<String>?): PhoneBarCatalog {
        val cards = listOf(
            PhoneMoreCard("agents", "Agents", PersonaIcons.agents, JHue.Indigo, count = 2, needs = true, target = PhoneMoreCard.Target.Agents),
            PhoneMoreCard("home", "Overview", PersonaIcons.home, JHue.Amber, target = PhoneMoreCard.Target.Place(OverviewRoute)),
            PhoneMoreCard("inbox", "Inbox", PersonaIcons.inbox, JHue.Orange, count = 3, needs = true, target = PhoneMoreCard.Target.Place(InboxRoute)),
            PhoneMoreCard("tasks", "Tasks", PersonaIcons.goal, JHue.Pink, count = 1, needs = true, target = PhoneMoreCard.Target.Place(CoreTasksRoute)),
            PhoneMoreCard("kb", "Knowledge", PersonaIcons.knowledge, JHue.Indigo, target = PhoneMoreCard.Target.Place(KnowledgeRoute)),
        )
        val available = cards.mapTo(HashSet()) { it.id }
        val initial = PhoneBarOrder.create(saved ?: listOf("inbox", "tasks"), available, messages = false)
        return PhoneBarCatalog(
            scope = scope,
            main = cards,
            away = emptyList(),
            initial = initial,
            chats = PhoneMoreCard("assistant", "Chats", PersonaIcons.conversation, JHue.Blue, count = 1, needs = true, target = PhoneMoreCard.Target.Chats),
            more = PhoneMoreCard("more", "More", PersonaIcons.allMachines, JHue.Gray, target = PhoneMoreCard.Target.More),
        )
    }

    @Test
    fun barEditingCommitsOnlyOnDoneAndDiscardsOnCancelOrScopeChange() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val store = PhoneChatResumeStore(app)
        val controller = PhoneChatResumeController(store)
        val scope = PhoneChatScope("pair-edit-test", "assistant")
        controller.bind(scope)
        controller.saveBar(emptyList(), scope)

        val editor = PhoneBarEditorState()
        editor.update(sampleCatalog(scope, controller.bar))
        assertEquals(listOf("assistant", "more"), editor.projection!!.tabs.map { it.id })

        // Agents is directly available in More when not pinned to the bar.
        val agents = editor.projection!!.main.first { it.id == "agents" }
        assertTrue(editor.projection!!.waitingInMore)

        // Search filters cards; entering Edit clears search and restores full grid.
        editor.query = "nonexistent-place"
        assertTrue(editor.projection!!.main.isEmpty())
        editor.startEdit()
        assertTrue(editor.editing)
        assertEquals("", editor.query)
        assertTrue(editor.projection!!.main.isNotEmpty())

        // Adding Agents then Cancelling discards the draft.
        assertTrue(editor.choose(agents))
        assertEquals(listOf("assistant", "agents", "more"), editor.projection!!.tabs.map { it.id })
        editor.cancel()
        assertFalse(editor.editing)
        assertEquals(listOf("assistant", "more"), editor.projection!!.tabs.map { it.id })
        assertEquals(emptyList<String>(), controller.bar)

        // Adding Agents then confirming Done persists to store.
        editor.startEdit()
        assertTrue(editor.choose(agents))
        assertTrue(editor.confirm(controller))
        assertFalse(editor.editing)
        assertEquals(listOf("agents"), controller.bar)

        // Switching assistant scope cancels any in-progress edit without committing.
        editor.update(sampleCatalog(scope, controller.bar))
        editor.startEdit()
        assertTrue(editor.removeFromBar(agents))
        val secondScope = PhoneChatScope("pair-edit-test", "second")
        editor.update(sampleCatalog(secondScope, null))
        assertFalse(editor.editing)
        assertEquals(listOf("agents"), store.readBar(scope))
    }

    @Test
    fun modeTransitionPreservesColdStartDeepLinksAndOnlySwitchesOnFalseToTrue() {
        // Cold start already in Chats first (null -> true): must NOT override deep-link tab.
        assertEquals(PhoneChatsModeTransition.None, resolvePhoneChatsModeTransition(null, true))
        // Cold start outside Chats first (null -> false): no-op.
        assertEquals(PhoneChatsModeTransition.None, resolvePhoneChatsModeTransition(null, false))
        // Explicit toggle off -> on enters trial and switches to Persona.
        assertEquals(PhoneChatsModeTransition.EnteredTrial, resolvePhoneChatsModeTransition(false, true))
        // Explicit toggle on -> off exits trial and triggers lossless rollback.
        assertEquals(PhoneChatsModeTransition.ExitedTrial, resolvePhoneChatsModeTransition(true, false))
        // Repeated recomposition with same value is a no-op.
        assertEquals(PhoneChatsModeTransition.None, resolvePhoneChatsModeTransition(true, true))
        assertEquals(PhoneChatsModeTransition.None, resolvePhoneChatsModeTransition(false, false))
    }

    @Test
    fun exitTrialRestoresRegularStacksHostTabAndAssistantSessionLosslessly() {
        val assistantStack = mutableListOf<androidx.navigation3.runtime.NavKey>(AssistantRoute)
        val agentChat = ChatRoute("box", "agent-1", ConversationKind.Agent)
        val agentsStack = mutableListOf<androidx.navigation3.runtime.NavKey>(AgentsRoute, agentChat)
        val hosts = SidebarRootHosts(assistantStack)
        val pageRoots = SidebarPageRoots()
        val stacks = mutableMapOf<AppTab, MutableList<androidx.navigation3.runtime.NavKey>>(
            AppTab.Persona to assistantStack,
            AppTab.Agents to agentsStack,
        )
        val regularSession = SessionKey("box", "regular-chat")
        val snapshot = RegularShellNavigationSnapshot(
            selectedTab = AppTab.Agents,
            personaRoot = InboxRoute,
            personaStack = listOf(InboxRoute),
            assistantStack = listOf(AssistantRoute),
            agentsStack = listOf(AgentsRoute, agentChat),
            activeAssistantSession = regularSession,
        )

        // Simulate user navigating around while Chats first was enabled.
        assistantStack.clear()
        assistantStack.add(AssistantRoute)
        agentsStack.clear()
        agentsStack.add(AgentsRoute)
        var restoredTab = AppTab.Persona
        var restoredAssistant: SessionKey? = null
        restoreRegularNavigationState(
            snapshot = snapshot,
            savedPosition = ShellPosition(tab = AppTab.Persona),
            embeddedAssistant = true,
            hosts = hosts,
            pageRoots = pageRoots,
            assistantStack = assistantStack,
            agentsStack = agentsStack,
            stacks = stacks,
            onShowHost = { root, entries ->
                hosts.activate(root, entries)
                stacks[AppTab.Persona] = hosts.current
            },
            onSelectTab = { restoredTab = it },
            onRestoreAssistantSession = { restoredAssistant = it },
        )

        assertEquals(AppTab.Agents, restoredTab)
        assertEquals(listOf(AgentsRoute, agentChat), agentsStack)
        assertEquals(listOf(InboxRoute), hosts.current)
        assertEquals(regularSession, restoredAssistant)

        // Cold-started in trial (snapshot == null) falls back to persisted ShellPosition stacks & tab.
        val savedAgent = ChatRoute("box", "saved-agent", ConversationKind.Agent)
        val savedAssistant = ChatRoute("box", "saved-assistant", ConversationKind.Assistant)
        agentsStack.clear()
        agentsStack.add(AgentsRoute)
        var coldRestoredTab = AppTab.Persona
        var coldRestoredAssistant: SessionKey? = null
        restoreRegularNavigationState(
            snapshot = null,
            savedPosition = ShellPosition(
                tab = AppTab.Agents,
                chats = mapOf(AppTab.Agents to savedAgent, AppTab.Persona to savedAssistant),
            ),
            embeddedAssistant = true,
            hosts = hosts,
            pageRoots = pageRoots,
            assistantStack = assistantStack,
            agentsStack = agentsStack,
            stacks = stacks,
            onShowHost = { root, entries ->
                hosts.activate(root, entries)
                stacks[AppTab.Persona] = hosts.current
            },
            onSelectTab = { coldRestoredTab = it },
            onRestoreAssistantSession = { coldRestoredAssistant = it },
        )
        assertEquals(AppTab.Agents, coldRestoredTab)
        assertEquals(listOf(AgentsRoute, savedAgent), agentsStack)
        assertEquals(SessionKey("box", "saved-assistant"), coldRestoredAssistant)
    }

    @Test
    fun bottomBarLongPressDragReordersAndPullUpReturnsShortcutToMore() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        val store = PhoneChatResumeStore(app)
        val controller = PhoneChatResumeController(store)
        val scope = PhoneChatScope("pair-bar-drag", "assistant")
        controller.bind(scope)
        controller.saveBar(listOf("inbox", "tasks"), scope)
        val editor = PhoneBarEditorState()
        editor.update(sampleCatalog(scope, controller.bar))

        ActivityScenario.launch(ComponentActivity::class.java).use { scenario ->
            scenario.onActivity { activity ->
                activity.setContent {
                    PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                        Column(
                            Modifier
                                .width(400.dp)
                                .height(800.dp)
                                .background(PersonaTheme.palette.background),
                        ) {
                            Box(Modifier.weight(1f)) {
                                PhoneMoreScreen(
                                    editor = editor,
                                    controller = controller,
                                    waitingDot = false,
                                    onOpenHistory = {},
                                    onOpenSettings = {},
                                    onOpenCard = {},
                                )
                            }
                            PhoneChatsBottomBar(
                                editor = editor,
                                selectedTabId = PhoneBarOrder.MORE_ID,
                                onSelectCard = {},
                            )
                        }
                    }
                }
            }
            rule.waitForIdle()
            assertEquals(listOf("assistant", "inbox", "tasks", "more"), editor.projection!!.tabs.map { it.id })

            // 1. Long-press drag `inbox` right across the strip to swap past `tasks`.
            rule.onNodeWithTag("phone-tab-inbox").performTouchInput {
                down(center)
                advanceEventTime(650L)
                moveBy(Offset(x = width * 1.4f, y = 0f))
                up()
            }
            rule.waitForIdle()
            assertTrue("bar drag should enter edit mode with draft", editor.editing)
            assertEquals(listOf("assistant", "tasks", "inbox", "more"), editor.projection!!.tabs.map { it.id })

            // 2. Drag `inbox` upward well above the strip to return it to More.
            rule.onNodeWithTag("phone-tab-inbox").performTouchInput {
                down(center)
                advanceEventTime(650L)
                moveBy(Offset(x = 0f, y = -350f))
                up()
            }
            rule.waitForIdle()
            assertEquals(listOf("assistant", "tasks", "more"), editor.projection!!.tabs.map { it.id })
            assertTrue(editor.projection!!.main.any { it.id == "inbox" })

            // 3. Before Done, stored order is unchanged; Cancel discards; Done commits.
            assertEquals(listOf("inbox", "tasks"), controller.bar)
            assertTrue(editor.confirm(controller))
            assertEquals(listOf("tasks"), controller.bar)
        }
    }

    @Test
    fun capturesLightAndDarkPhoneMoreAndTabStripShots() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        val store = PhoneChatResumeStore(app)
        val controller = PhoneChatResumeController(store)
        val scope = PhoneChatScope("pair-shots", "assistant")
        controller.bind(scope)
        controller.saveBar(listOf("inbox", "tasks"), scope)
        val editor = PhoneBarEditorState()
        editor.update(sampleCatalog(scope, controller.bar))

        var dark by mutableStateOf(false)
        ActivityScenario.launch(ComponentActivity::class.java).use { scenario ->
            scenario.onActivity { activity ->
                activity.setContent {
                    PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                        Column(
                            Modifier
                                .testTag("phone-chats-shot")
                                .width(400.dp)
                                .height(800.dp)
                                .background(PersonaTheme.palette.background),
                        ) {
                            Box(Modifier.weight(1f)) {
                                PhoneMoreScreen(
                                    editor = editor,
                                    controller = controller,
                                    waitingDot = false,
                                    onOpenHistory = {},
                                    onOpenSettings = {},
                                    onOpenCard = {},
                                )
                            }
                            PhoneChatsBottomBar(
                                editor = editor,
                                selectedTabId = PhoneBarOrder.MORE_ID,
                                onSelectCard = {},
                            )
                        }
                    }
                }
            }

            // Verify browse mode in Light & Dark
            var lightPixel: Int? = null
            for (d in listOf(false, true)) {
                dark = d
                Snapshot.sendApplyNotifications()
                rule.waitForIdle()
                rule.onNodeWithTag("phone-more-page").assertIsDisplayed()
                rule.onNodeWithTag("phone-tab-assistant").assertIsDisplayed()
                rule.onNodeWithTag("phone-tab-inbox").assertIsDisplayed()
                rule.onNodeWithTag("phone-tab-tasks").assertIsDisplayed()
                rule.onNodeWithTag("phone-tab-more").assertIsDisplayed()
                rule.onNodeWithTag("more-card-agents").assertIsDisplayed()
                rule.onNodeWithTag("more-search").assertIsDisplayed()
                val bitmap = rule.onNodeWithTag("phone-chats-shot").captureToImage().asAndroidBitmap()
                if (!d) lightPixel = bitmap.getPixel(10, 10)
                else assertTrue("light and dark must differ", lightPixel != bitmap.getPixel(10, 10))
                File(outDir(), "phone-chats-more-${if (d) "dark" else "light"}.png").outputStream()
                    .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            }

            // Enter Edit mode via tap and capture Light & Dark editing screenshots
            rule.onNodeWithTag("phone-bar-edit").performClick()
            rule.waitForIdle()
            rule.onNodeWithTag("phone-bar-done").assertIsDisplayed()
            rule.onNodeWithTag("phone-bar-cancel").assertIsDisplayed()
            rule.onAllNodesWithTag("more-search").assertCountEquals(0)
            for (d in listOf(false, true)) {
                dark = d
                Snapshot.sendApplyNotifications()
                rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("phone-chats-shot").captureToImage().asAndroidBitmap()
                File(outDir(), "phone-chats-more-edit-${if (d) "dark" else "light"}.png").outputStream()
                    .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            }
        }
    }
}
