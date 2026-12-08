package persona.feature.settings

import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsOn
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTextReplacement
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AppUpdate
import persona.core.contracts.api.AppUpdates
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.PairingRequest
import persona.core.contracts.api.PairingService
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons
import persona.core.navigation.SettingsPage

// Robolectric's own screen size: under custom w/h qualifiers a Compose dialog with a text field never idles.
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-xhdpi")
class SidebarPagesSettingsPageTest {
    @get:Rule val rule = createComposeRule()

    private class FakeStore(
        initial: SidebarNavigationState = SidebarNavigationState(syncStatus = NavigationSyncStatus.Synced),
    ) : SidebarNavigationStore {
        private val mutable = MutableStateFlow(initial)
        override val state: StateFlow<SidebarNavigationState> = mutable.asStateFlow()
        val updates = mutableListOf<SidebarPrefs>()
        var refreshes = 0
        override suspend fun refresh() { refreshes++ }
        override suspend fun update(prefs: SidebarPrefs): Boolean {
            updates += prefs
            mutable.value = mutable.value.copy(prefs = prefs)
            return true
        }
        override fun clearError() {
            mutable.value = mutable.value.copy(errorMessage = null)
        }
    }

    private fun samplePages() = listOf(
        SidebarOrganizerPage("inbox", "Inbox", PersonaIcons.inbox),
        SidebarOrganizerPage("todos", "To-dos", PersonaIcons.todo),
        SidebarOrganizerPage("routines", "Scheduled tasks", PersonaIcons.schedule),
        SidebarOrganizerPage("p:ext/ungrouped", "Quick Notes", PersonaIcons.skills),
        SidebarOrganizerPage("p:fin/budget", "Budget", PersonaIcons.skills, group = SidebarPageGroup("finance", "Finance")),
        SidebarOrganizerPage("settings", "Settings", PersonaIcons.settings),
    )

    @Test fun defaultSwitchesMatchWebAndSettingsCanToggleGroupAndReset() {
        val store = FakeStore()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.waitForIdle()
        assertEquals(1, store.refreshes)

        // Fresh default parity with Web #19696: Inbox, To-dos, and grouped extension Budget start ON;
        // Scheduled tasks, ungrouped Quick Notes, and Settings start OFF ("Under More").
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-inbox"))
        rule.onNodeWithTag("sidebar-organizer-toggle-inbox").assertIsOn()
        rule.onNodeWithTag("sidebar-organizer-toggle-todos").assertIsOn()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-routines"))
        rule.onNodeWithTag("sidebar-organizer-toggle-routines").assertIsOff()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-p:ext/ungrouped"))
        rule.onNodeWithTag("sidebar-organizer-toggle-p:ext/ungrouped").assertIsOff()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-p:fin/budget"))
        rule.onNodeWithTag("sidebar-organizer-toggle-p:fin/budget").assertIsOn()

        // Settings is no longer locked: starts OFF ("Under More"), switch is enabled, and group picker is available.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-settings"))
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").assertIsEnabled().assertIsOff()
        rule.onNodeWithTag("sidebar-organizer-group-settings").assertExists()

        // Toggle Settings ON -> persisted in shown and reflected immediately.
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").performClick()
        rule.waitForIdle()
        assertEquals(listOf("settings"), store.state.value.prefs.shown)
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").assertIsOn()

        // Move To-dos up -> swaps with Inbox.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-todos"))
        rule.onNodeWithTag("sidebar-organizer-up-todos").performClick()
        rule.waitForIdle()
        assertEquals(
            listOf("todos", "inbox", "routines", "p:ext/ungrouped", "p:fin/budget", "settings"),
            store.state.value.prefs.order,
        )

        // Create a custom group and move Settings into it.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-new-group"))
        rule.onNodeWithTag("sidebar-organizer-new-group").performClick()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("sidebar-organizer-group-name-input")))
            .performTextReplacement("Work")
        rule.onNodeWithText("Save").performClick()
        rule.waitForIdle()
        val workGroup = store.state.value.prefs.groups.first { it.id.startsWith("u:") && it.title == "Work" }

        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-settings"))
        rule.onNodeWithTag("sidebar-organizer-group-settings").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Work") and hasClickAction()).performClick()
        rule.waitForIdle()
        assertEquals(workGroup.id, store.state.value.prefs.assign["settings"])

        // Reset restores defaults (Settings returns OFF / Under More).
        rule.onNodeWithTag("sidebar-organizer-reset").performClick()
        rule.waitForIdle()
        assertEquals(SidebarPrefs.Empty, store.state.value.prefs)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-settings"))
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").assertIsOff()
    }

    @Test fun organizerReorderKeepsThePositionOfARestoredPage() {
        val prefs = SidebarPrefs(order = listOf("inbox", "health", "todos", "routines", "settings"))
        val store = FakeStore(SidebarNavigationState(prefs = prefs, syncStatus = NavigationSyncStatus.Synced))
        val original = samplePages().filter { it.key in setOf("inbox", "todos", "routines", "settings") }
        val available = mutableStateOf(original)
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = available.value, onBack = {})
            }
        }
        rule.onAllNodesWithTag("sidebar-organizer-row-health").assertCountEquals(0)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-todos"))
        rule.onNodeWithTag("sidebar-organizer-up-todos").performClick()
        rule.waitForIdle()
        assertEquals(
            prefs.copy(order = listOf("todos", "health", "inbox", "routines", "settings")),
            store.updates.single(),
        )

        rule.runOnIdle {
            available.value = original.toMutableList().apply {
                add(3, SidebarOrganizerPage("health", "Health", PersonaIcons.skills))
            }
        }
        val restored = rule.onNodeWithTag("sidebar-organizer-row-health")
        val inbox = rule.onNodeWithTag("sidebar-organizer-row-inbox")
        assertTrue(restored.fetchSemanticsNode().boundsInRoot.top < inbox.fetchSemanticsNode().boundsInRoot.top)
    }

    @Test fun legacyAssignAndMovingHiddenPageIntoGroupMatchWeb() {
        val store = FakeStore(
            SidebarNavigationState(
                prefs = SidebarPrefs(
                    order = listOf("inbox", "health", "todos", "routines", "settings"),
                    hidden = listOf("routines"),
                    groups = listOf(SidebarPageGroup("", null), SidebarPageGroup("u:daily", "Daily")),
                    assign = mapOf("settings" to ""),
                ),
                syncStatus = NavigationSyncStatus.Synced,
            ),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.waitForIdle()
        // Legacy `assign: { settings: "" }` keeps Settings switched ON.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-settings"))
        rule.onNodeWithTag("sidebar-organizer-toggle-settings").assertIsOn()

        // Moving previously hidden Scheduled tasks into Daily clears hidden and turns it ON.
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-routines"))
        rule.onNodeWithTag("sidebar-organizer-toggle-routines").assertIsOff()
        rule.onNodeWithTag("sidebar-organizer-group-routines").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Daily") and hasClickAction()).performClick()
        rule.waitForIdle()
        val moved = store.updates.single()
        assertFalse("routines" in moved.hidden)
        assertEquals("u:daily", moved.assign["routines"])
        assertEquals(listOf("inbox", "health", "todos", "routines", "settings"), moved.order)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-row-routines"))
        rule.onNodeWithTag("sidebar-organizer-toggle-routines").assertIsOn().performClick()
        rule.waitForIdle()
        val folded = store.updates[1]
        assertEquals(2, store.updates.size)
        assertTrue("routines" in folded.hidden)
        assertEquals(moved.order, folded.order)
        rule.onNodeWithTag("sidebar-organizer-toggle-routines").assertIsOff()
    }

    @Test fun readOnlyDeviceShowsNoticeAndDisablesEdits() {
        val store = FakeStore(
            SidebarNavigationState(
                prefs = SidebarPrefs(hidden = listOf("routines")),
                syncStatus = NavigationSyncStatus.ReadOnly,
            ),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.onNodeWithTag("sidebar-organizer-readonly").assertExists()
        rule.onNodeWithText("Read-only device").assertExists()
        rule.onNodeWithTag("sidebar-organizer-toggle-inbox").assertIsNotEnabled()
        rule.onAllNodesWithTag("sidebar-organizer-reset").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-organizer-new-group").assertCountEquals(0)
    }

    @Test fun localOnlyHubShowsLocalOnlyCaption() {
        val store = FakeStore(SidebarNavigationState(syncStatus = NavigationSyncStatus.LocalOnly))
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SidebarPagesSettingsPage(store = store, availablePages = samplePages(), onBack = {})
            }
        }
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("sidebar-organizer-sync-note"))
        rule.onNodeWithText("Saved on this device only. Update your Hub to sync across devices.").assertExists()
    }

    @Test fun settingsHomeShowsOrganizeSidebarEntryAndOpensIt() {
        val store = FakeStore()
        val opened = mutableListOf<SettingsPage>()
        val services = SettingsServices(
            pairing = object : PairingService {
                override val isPaired = MutableStateFlow(true)
                override suspend fun pair(request: PairingRequest) = Unit
                override suspend fun unpair() = Unit
            },
            connection = object : HubConnection {
                override val state = MutableStateFlow(ConnectionState.Online)
                override val events = MutableSharedFlow<ServerEvent>()
                override fun reconnect() = Unit
                override fun send(message: JsonObject) = false
            },
            sessions = object : SessionsRepository {
                override val machines = MutableStateFlow(emptyList<Machine>())
                override val sessions = MutableStateFlow(emptyList<Session>())
                override suspend fun refresh() = Unit
            },
            updates = object : AppUpdates { override suspend fun check(): AppUpdate? = null },
            sidebarNavigation = store,
            sidebarOrganizerPages = samplePages(),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SettingsHomePage(
                    services = services, query = "sidebar", onQuery = {},
                    extensionsAvailable = false, inboxSources = false, extensionSummary = null,
                    channelsAvailable = false, channelList = null, knowledgeSelectionAvailable = false,
                    connection = ConnectionState.Online, translationValue = null, hubUpdateStatus = null, updateValue = null,
                    selected = null, onOpen = { opened += it }, onNavigate = null, onClose = null,
                    onDemo = null, onExitDemo = null, footer = {},
                )
            }
        }
        rule.onNodeWithText("Organize sidebar").assertExists().performClick()
        assertEquals(listOf(SettingsPage.SidebarPages), opened)
    }
}
