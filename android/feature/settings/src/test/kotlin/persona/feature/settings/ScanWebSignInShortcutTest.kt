package persona.feature.settings

import android.content.Context
import android.content.res.Configuration
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.Locale
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AppUpdate
import persona.core.contracts.api.AppUpdates
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceSettings
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.PairingRequest
import persona.core.contracts.api.PairingService
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.LocalNativeTemplateStore
import persona.core.designsystem.NativeTemplateStore
import persona.core.designsystem.PersonaTemplate
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h3600dp-xhdpi")
class ScanWebSignInShortcutTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val shortSettingsTemplate = PersonaTemplate(
        id = "agent-console",
        name = mapOf("en" to "Agent Console"),
        browser = PersonaTemplate.Browser(
            mainChat = "plain",
            agentsView = "active",
            settingsView = "short",
        ),
    )

    private fun services(
        paired: Boolean = true,
        demo: Boolean = false,
        deviceSettings: DeviceSettings? = ScriptedBrowserLoginHub(),
    ) = SettingsServices(
        pairing = object : PairingService {
            override val isPaired = MutableStateFlow(paired)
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
        deviceSettings = deviceSettings,
    )

    @Test fun availabilityRuleRequiresPairedNonDemoDeviceSettingsAndBrowserQrFeature() {
        val hub = ScriptedBrowserLoginHub()
        assertTrue(browserLoginScanAvailable(hub, setOf("browser_qr_match"), paired = true, demo = false))
        assertTrue(browserLoginScanAvailable(hub, setOf("browser_qr_login"), paired = true, demo = false))
        assertFalse(browserLoginScanAvailable(hub, emptySet(), paired = true, demo = false))
        assertFalse(browserLoginScanAvailable(hub, setOf("browser_qr_match"), paired = false, demo = false))
        assertFalse(browserLoginScanAvailable(hub, setOf("browser_qr_match"), paired = true, demo = true))
        assertFalse(browserLoginScanAvailable(null, setOf("browser_qr_match"), paired = true, demo = false))
    }

    @Test fun shortcutRendersAtTopOfSettingsHomeAndShortSettingsAndLaunchesScanner() {
        val store = AppStyleStore(rule.activity)
        val shortStore = NativeTemplateStore(
            rule.activity.getSharedPreferences("scan-shortcut-test", Context.MODE_PRIVATE).apply { edit().clear().commit() },
        )
        var query by mutableStateOf("")
        var features by mutableStateOf(setOf("browser_qr_match"))
        var currentServices by mutableStateOf(services())

        rule.setContent {
            CompositionLocalProvider(
                LocalAppStyleStore provides store,
                LocalHubFeatures provides features,
                LocalNativeTemplateStore provides shortStore,
            ) {
                PersonaTheme(reduceMotion = true) {
                    SettingsHomePage(
                        services = currentServices,
                        query = query,
                        onQuery = { query = it },
                        extensionsAvailable = false,
                        inboxSources = false,
                        extensionSummary = null,
                        channelsAvailable = false,
                        channelList = null,
                        knowledgeSelectionAvailable = false,
                        connection = ConnectionState.Online,
                        translationValue = null,
                        hubUpdateStatus = null,
                        updateValue = null,
                        selected = null,
                        onOpen = {},
                        onNavigate = {},
                        onClose = null,
                        onDemo = null,
                        onExitDemo = null,
                        footer = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        val scanLabel = rule.activity.getString(R.string.settings_browser_login_scan)
        assertEquals("Scan to sign in on the web", scanLabel)
        rule.onNodeWithTag("settings-scan-web-sign-in").assertExists()
        val scanTop = rule.onNodeWithText(scanLabel).fetchSemanticsNode().boundsInRoot.top
        val prefsTop = rule.onNodeWithText("Preferences").fetchSemanticsNode().boundsInRoot.top
        assertTrue("Expected scan shortcut above Preferences group", scanTop < prefsTop)

        // Clicking launches PairingScanActivity with photo selection disabled.
        rule.onNodeWithText(scanLabel).performClick()
        rule.waitForIdle()
        val launched = shadowOf(rule.activity).nextStartedActivityForResult
        assertNotNull("Expected scan shortcut to launch PairingScanActivity", launched)
        assertEquals(PairingScanActivity::class.java.name, launched.intent.component?.className)
        assertTrue(launched.intent.getBooleanExtra(PairingScanActivity.DisablePhoto, false))

        // Also visible at top in shortSettings mode.
        rule.runOnIdle { assertTrue(shortStore.apply(shortSettingsTemplate)) }
        rule.waitForIdle()
        rule.onNodeWithTag("settings-scan-web-sign-in").assertExists()

        // Searchable by title and legacy alias.
        rule.runOnIdle { query = "scan" }
        rule.waitForIdle()
        rule.onNodeWithText(scanLabel).assertExists()

        rule.runOnIdle { query = "qr" }
        rule.waitForIdle()
        rule.onNodeWithText(scanLabel).assertExists()

        // Hidden when feature flag is absent or in demo mode.
        rule.runOnIdle {
            query = ""
            features = emptySet()
        }
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText(scanLabel).fetchSemanticsNodes().size)

        rule.runOnIdle {
            features = setOf("browser_qr_match")
            currentServices = services(demo = true)
        }
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithText(scanLabel).fetchSemanticsNodes().size)
    }

    @Test fun canonicalLocalizedLabelsMatchIosInAllThreeLanguages() {
        val context: Context = rule.activity
        val expected = mapOf(
            "en" to "Scan to sign in on the web",
            "zh-CN" to "扫码登录网页",
            "ja" to "Webログインをスキャン",
        )
        for ((lang, label) in expected) {
            val cfg = Configuration(context.resources.configuration).apply { setLocale(Locale.forLanguageTag(lang)) }
            val res = context.createConfigurationContext(cfg).resources
            assertEquals(lang, label, res.getString(R.string.settings_browser_login_scan))
            assertTrue(
                "$lang aliases must match title or QR keywords",
                settingsSearchMatches(
                    query = label,
                    title = res.getString(R.string.settings_browser_login_scan),
                    aliases = res.getString(R.string.settings_browser_login_scan_aliases),
                ),
            )
        }
    }
}
