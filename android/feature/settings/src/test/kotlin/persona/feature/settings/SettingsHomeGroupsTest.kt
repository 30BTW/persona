package persona.feature.settings

import android.content.Context
import android.content.res.Configuration
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.*
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AssistantSettingsRoute
import persona.core.navigation.SavedPromptsRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute
import java.util.Locale

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h2600dp-xhdpi")
class SettingsHomeGroupsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private class FakeSidebarStore : SidebarNavigationStore {
        override val state: StateFlow<SidebarNavigationState> = MutableStateFlow(SidebarNavigationState())
        override suspend fun refresh() = Unit
        override suspend fun update(prefs: SidebarPrefs): Boolean = true
        override suspend fun reset(): Boolean = true
        override fun clearError() = Unit
    }

    private fun services(demo: Boolean = false) = SettingsServices(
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
        demo = demo,
        hubs = HubGroups.None,
        managers = FakeManagers(),
        sidebarNavigation = FakeSidebarStore(),
    )

    private fun top(text: String) = rule.onAllNodesWithText(text)[0].fetchSemanticsNode().boundsInRoot.top

    @Test fun homeGroupsAlignWithWebAndPromoteSavedPrompts() {
        val store = AppStyleStore(rule.activity)
        val navigated = mutableListOf<NavKey>()
        val opened = mutableListOf<SettingsPage>()
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    SettingsHomePage(
                        services = services(), query = "", onQuery = {},
                        extensionsAvailable = false, inboxSources = false, extensionSummary = null,
                        channelsAvailable = false, channelList = null, knowledgeSelectionAvailable = false,
                        connection = ConnectionState.Online, translationValue = null, hubUpdateStatus = null,
                        updateValue = null, selected = null,
                        onOpen = { opened += it }, onNavigate = { navigated += it },
                        onClose = null, onDemo = null, onExitDemo = null, footer = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        // Assistant group promotes Saved Prompts directly after Assistant profile.
        val assistantOrder = listOf("Models", "Assistant profile", "Saved Prompts", "Integrations & Extensions", "Agent")
        assistantOrder.zipWithNext().forEach { (a, b) -> assertTrue("$a before $b", top(a) < top(b)) }
        // Device group aligns with Web General/Appearance/Advanced while preserving mobile-exclusive items.
        val deviceOrder = listOf("This device", "General", "Appearance", "Notifications and background", "Default digital assistant", "Storage", "Advanced")
        deviceOrder.zipWithNext().forEach { (a, b) -> assertTrue("$a before $b", top(a) < top(b)) }
        // Streamlined Hub group keeps Connection, Hubs, Avatar, followed by untitled Labs at the bottom.
        val hubOrder = listOf("Hub", "Connection", "Hubs", "Avatar", "Labs")
        hubOrder.zipWithNext().forEach { (a, b) -> assertTrue("$a before $b", top(a) < top(b)) }
        // Consolidated items and temporary native chats toggle stay off Settings home.
        listOf("Language", "Organize sidebar", "Translation", "About and updates", "Assistants", "Devices", "Open native chats by default")
            .forEach { label -> assertEquals("Expected $label off Settings home", 0, rule.onAllNodesWithText(label).fetchSemanticsNodes().size) }

        rule.onNodeWithText("Saved Prompts").performClick()
        assertEquals(listOf<NavKey>(SavedPromptsRoute), navigated)
        rule.onNodeWithText("General").performClick()
        rule.onNodeWithText("Advanced").performClick()
        rule.onNodeWithText("Labs").performClick()
        assertEquals(listOf(SettingsPage.General, SettingsPage.Advanced, SettingsPage.Labs), opened)
    }

    @Test fun demoModeHidesSavedPromptsAndAdvancedManagersWhileKeepingAdvancedNonEmpty() {
        var page by mutableStateOf("settings")
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                SettingsScreen(services(demo = true), initialPage = page, onNavigate = {})
            }
        }
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText("Saved Prompts").fetchSemanticsNodes().size)
        assertEquals(1, rule.onAllNodesWithText("Advanced").fetchSemanticsNodes().size)
        page = "advanced"
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText("Assistants").fetchSemanticsNodes().size)
        rule.onNodeWithText("Devices").assertExists()
    }

    @Test fun generalAndAdvancedPagesNavigateAndSurviveBack() {
        val store = AppStyleStore(rule.activity)
        store.setNativeInboxChats(true)
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    SettingsScreen(services())
                }
            }
        }
        rule.waitForIdle()
        // General -> Language -> Back -> General -> Back -> Settings home.
        rule.onNodeWithText("General").performClick()
        rule.onNodeWithText("Language").assertExists()
        rule.onNodeWithText("Organize sidebar").assertExists()
        rule.onNodeWithText("Translation").assertExists()
        rule.onNodeWithText("About and updates").assertExists()
        rule.onNodeWithText("Language").performClick()
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("Organize sidebar").assertExists()
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("Appearance").assertExists()

        // Advanced -> Assistants / Devices only (native inbox chats moved to Labs).
        rule.onNodeWithText("Advanced").performClick()
        rule.onNodeWithText("Assistants").assertExists()
        rule.onNodeWithText("Devices").assertExists()
        assertEquals(0, rule.onAllNodesWithText("Open native chats by default").fetchSemanticsNodes().size)
        rule.onNodeWithText("Devices").performClick()
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("Assistants").assertExists()
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("Appearance").assertExists()

        // Labs -> hosts consolidated native inbox chats toggle and returns cleanly on back.
        rule.onNodeWithText("Labs").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Open native chats by default").performClick()
        rule.waitForIdle()
        assertFalse(store.nativeInboxChats.value)
        rule.runOnIdle { rule.activity.onBackPressedDispatcher.onBackPressed() }
        rule.onNodeWithText("Appearance").assertExists()
    }

    @Test fun twoPaneSelectionHighlightsParentGroupOnlyWhenNotSearching() {
        val general = SettingsPageRoute(SettingsPage.General)
        val advanced = SettingsPageRoute(SettingsPage.Advanced)
        for (child in listOf(SettingsPage.Language, SettingsPage.SidebarPages, SettingsPage.Translation, SettingsPage.About)) {
            assertTrue(settingsHomeEntrySelected(general, SettingsPageRoute(child), searching = false))
            assertFalse(settingsHomeEntrySelected(general, SettingsPageRoute(child), searching = true))
            assertTrue(settingsHomeEntrySelected(SettingsPageRoute(child), SettingsPageRoute(child), searching = true))
        }
        for (child in listOf(SettingsPage.Managers, SettingsPage.Devices)) {
            assertTrue(settingsHomeEntrySelected(advanced, SettingsPageRoute(child), searching = false))
            assertFalse(settingsHomeEntrySelected(advanced, SettingsPageRoute(child), searching = true))
            assertTrue(settingsHomeEntrySelected(SettingsPageRoute(child), SettingsPageRoute(child), searching = true))
        }
        assertTrue(settingsHomeEntrySelected(SavedPromptsRoute, SavedPromptsRoute, searching = false))
        assertTrue(settingsHomeEntrySelected(SettingsPageRoute(SettingsPage.Labs), SettingsPageRoute(SettingsPage.Labs), searching = false))
        assertFalse(settingsHomeEntrySelected(SettingsPageRoute(SettingsPage.Advanced), SettingsPageRoute(SettingsPage.Labs), searching = false))
        assertFalse(settingsHomeEntrySelected(AssistantSettingsRoute, SavedPromptsRoute, searching = false))
    }

    @Test fun searchFindsPromotedAndConsolidatedEntriesAcrossAllThreeLocales() {
        val store = AppStyleStore(rule.activity)
        var query by mutableStateOf("")
        val opened = mutableListOf<SettingsPage>()
        val navigated = mutableListOf<NavKey>()
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    SettingsHomePage(
                        services = services(), query = query, onQuery = { query = it },
                        extensionsAvailable = false, inboxSources = false, extensionSummary = null,
                        channelsAvailable = false, channelList = null, knowledgeSelectionAvailable = false,
                        connection = ConnectionState.Online, translationValue = null, hubUpdateStatus = null,
                        updateValue = null, selected = null,
                        onOpen = { opened += it }, onNavigate = { navigated += it },
                        onClose = null, onDemo = null, onExitDemo = null, footer = {},
                    )
                }
            }
        }
        for ((term, expectedLabel) in listOf(
            "slash" to "Saved Prompts",
            "language" to "Language",
            "sidebar" to "Organize sidebar",
            "translation" to "Translation",
            "update" to "About and updates",
            "assistants" to "Assistants",
            "devices" to "Devices",
            "native chats" to "Labs",
            "labs" to "Labs",
        )) {
            rule.runOnIdle { query = term }
            rule.waitForIdle()
            rule.onNodeWithText(expectedLabel).assertExists()
        }
        rule.runOnIdle { query = "native chats" }
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText("Open native chats by default").fetchSemanticsNodes().size)
        rule.onNodeWithText("Labs").performClick()
        assertEquals(listOf(SettingsPage.Labs), opened)
        opened.clear()
        rule.runOnIdle { query = "devices" }
        rule.waitForIdle()
        rule.onNodeWithText("Devices").performClick()
        assertEquals(listOf(SettingsPage.Devices), opened)
        rule.runOnIdle { query = "slash" }
        rule.waitForIdle()
        rule.onNodeWithText("Saved Prompts").performClick()
        assertEquals(listOf<NavKey>(SavedPromptsRoute), navigated)

        // Verify all new home strings & aliases exist cleanly in en, zh-CN, and ja.
        val context: Context = rule.activity
        for (lang in listOf("en", "zh-CN", "ja")) {
            val cfg = Configuration(context.resources.configuration).apply { setLocale(Locale.forLanguageTag(lang)) }
            val res = context.createConfigurationContext(cfg).resources
            assertTrue(settingsSearchMatches(res.getString(R.string.settings_home_prompts), res.getString(R.string.settings_home_prompts),
                res.getString(R.string.settings_home_prompts_detail), res.getString(R.string.settings_search_prompts_aliases)))
            assertTrue(settingsSearchMatches(res.getString(R.string.settings_home_general), res.getString(R.string.settings_home_general),
                res.getString(R.string.settings_home_general_detail), res.getString(R.string.settings_search_general_aliases)))
            assertTrue(settingsSearchMatches(res.getString(R.string.settings_home_advanced), res.getString(R.string.settings_home_advanced),
                res.getString(R.string.settings_home_advanced_detail), res.getString(R.string.settings_search_advanced_aliases)))
            assertTrue(settingsSearchMatches(res.getString(R.string.settings_home_labs), res.getString(R.string.settings_home_labs),
                res.getString(R.string.settings_home_labs_detail), res.getString(R.string.settings_search_labs_aliases)))
        }
    }
}
