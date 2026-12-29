package persona.feature.assistant

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.NavigationFetchResult
import persona.core.contracts.api.NavigationPreferencesApi
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.NavigationWire
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.SocketHello
import persona.core.data.SidebarNavigationRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JAssistantSwitcherHeader
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.OverviewSnapshot
import persona.feature.assistant.overview.OverviewActions
import persona.feature.assistant.overview.OverviewScreen

/** Exercise the phone path with a real repository and an older server's response, without seeding an enabled list. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "zh-rCN-w340dp-h860dp-xhdpi")
class SidebarUpgradeTest {
    @get:Rule val rule = createComposeRule()

    @Test fun oldServerDrawerOpensOverviewAndKeepsSecondaryPagesReachable() {
        val connection = object : HubConnection {
            override val currentHello = MutableStateFlow<SocketHello?>(
                SocketHello(1, Hello(features = listOf("navigation_sidebar_visibility_v1"))),
            )
            override val state = MutableStateFlow(ConnectionState.Online)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = false
        }
        val api = object : NavigationPreferencesApi {
            override suspend fun readNavigation(): NavigationFetchResult {
                val record = NavigationWire.decode("""{"pages":{"shown":["kb","messages"],"assign":{"kb":""}}}""")
                return NavigationFetchResult.Loaded(record.pages, record.sidebarOmitted, record.sidebarEnabled)
            }
            override suspend fun putSidebarPages(pages: SidebarPrefs) = error("Reading must not edit the layout")
            override suspend fun patchSidebarVisibility(page: String, omitted: Boolean) = error("Unexpected edit")
        }
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val navigation = try {
            val store = SidebarNavigationRepository(api, connection, scope)
            runBlocking { withTimeout(5_000) {
                store.state.first { it.canEditVisibility && it.syncStatus == NavigationSyncStatus.Synced }
            } }
        } finally {
            scope.cancel()
        }
        val main = Session("desk", "main", title = "Main")
        val recent = Session("desk", "plan", title = "Weekend plans")
        var night by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        var overview by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = night, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    if (overview) {
                        OverviewScreen(OverviewSnapshot(), emptyList(), emptyList(), null, OverviewActions(), onBack = { overview = false })
                    } else CompositionLocalProvider(LocalHomeDrawer provides (style == AppStyle.Glass)) {
                        AssistantDrawer(
                            query = "", onQuery = {}, active = main.key, hasMain = true,
                            groups = ConversationGroups(main, emptyList(), listOf(recent), recent = listOf(recent)),
                            onEnd = null, onMain = {}, onOpen = {}, onInfo = {}, onNew = {}, onSettings = {},
                            onOverview = { overview = true }, onInbox = {}, tasksSplit = SidebarTasksSplit({}, {}),
                            pages = listOf(
                                NavItem("messages", "Messages", PersonaIcons.messagesApp),
                                NavItem("machines", "Computers", PersonaIcons.machine),
                                NavItem("extension:wellness/log", "Wellness", PersonaIcons.health),
                            ),
                            switcher = { head, trailing, _ ->
                                JAssistantSwitcherHeader(name = "Persona", status = "", expanded = false,
                                    onClick = {}, modifier = head, avatar = {}, trailing = trailing)
                            },
                            navigation = navigation,
                        )
                    }
                }
            }
        }
        val directory = File("build/sidebar-upgrade").apply { mkdirs() }
        for (theme in AppStyle.entries) for (dark in listOf(false, true)) {
            rule.runOnIdle { style = theme; night = dark }
            rule.waitForIdle()
            File(directory, "$theme-$dark.png").outputStream().use {
                rule.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
        for (page in listOf("home", "inbox", "tasks", "todos", "kb", "messages")) {
            rule.onNodeWithTag("sidebar-nav-grid-$page").assertIsDisplayed()
        }
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onNodeWithTag("sidebar-more-item-machines").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-more-item-p:wellness/log").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-nav-grid-home").performClick()
        rule.onNodeWithTag("overview-screen").assertIsDisplayed()
    }
}
