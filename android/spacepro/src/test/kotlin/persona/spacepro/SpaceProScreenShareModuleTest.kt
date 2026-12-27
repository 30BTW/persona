package persona.spacepro

import android.content.ComponentName
import android.content.Context
import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.serialization.json.jsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.ManagersEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ExtensionListing
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubNetwork
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.state.HubModuleFlags
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialDeskPresetsModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspaceSnapshot
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.toDetachedAgentWindowSlice
import persona.spacepro.state.toRemoteScreenWindowSlice
import persona.spacepro.ui.QuickSwitchTarget
import persona.spacepro.ui.RemoteScreenWindow
import persona.spacepro.ui.SpatialInterface
import persona.spacepro.ui.SpatialQuickSwitcherModel

/** Computers' live screens follow the `screen-share` module of the hub they belong to (#44529). */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1120dp-h700dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProScreenShareModuleTest {
    private val app: Context = RuntimeEnvironment.getApplication()

    init {
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val on = setOf("modules", "module.screen-share", "module.mail")
    private val off = setOf("modules", "module.mail")
    private val older = setOf("extensions", "inbox_sources")
    private val mac = Machine(id = "m1", name = "Studio Mac", online = true)
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private val controller = SpatialAppController(scope = scope)

    @After fun tearDown() {
        PicoOsHooks.openDetachedRemoteScreenWindowHookForTest = null
        controller.teardownActiveHubForTest()
        scope.cancel()
    }

    private fun live(flags: Set<String> = emptySet()) = SpatialUiState(
        workspaceMode = WorkspaceMode.Live(HUB_URL, "hub-a", ConnectionState.Online),
        machines = listOf(mac),
        remoteScreenCredentials = RemoteScreenCredentials(hubUrl = HUB_URL, bearerToken = "tok", systemTrusted = true),
        hubModuleFlags = flags,
    )

    /** What the hub in use publishes, as its hello or its roster brings it. */
    private fun publish(features: Set<String>) = synchronized(controller.runtimeForTest().hubStorageLock) {
        controller.connectionCoordinatorForTest().onHubModulesLocked(features)
    }

    private fun screens(state: SpatialUiState) =
        SpatialQuickSwitcherModel.buildEntries(state).count { it.target is QuickSwitchTarget.RemoteScreen }

    private fun assertOffered(offered: Boolean, state: SpatialUiState = controller.state.value) {
        assertEquals(offered, state.screenShareAllowed)
        assertEquals(if (offered) 1 else 0, screens(state))
        assertEquals(offered, state.remoteScreenTargetFor(mac.id) != null)
        val plan = SpatialDeskPresetsModel.planFor(SpatialDeskPresetKind.MultiAgentCommand, state)
        assertEquals(offered, plan.remoteScreenMachine != null)
        assertEquals(offered, state.toDetachedAgentWindowSlice(null).toScopedUiState().screenShareAllowed)
    }

    @Test fun aHubWithTheFlagOffersItsLiveScreens() {
        controller.seedTestStateForTest(live())
        publish(on)
        assertOffered(true)
    }

    @Test fun aHubThatPublishesModulesWithoutTheFlagHidesThemUntilItIsBack() {
        controller.seedTestStateForTest(live())
        publish(off)
        assertOffered(false)
        controller.openRemoteScreenWindow(context = null, machine = mac)
        assertNull(controller.state.value.activeRemoteScreenMachineId)

        publish(on)
        assertOffered(true)
        controller.openRemoteScreenWindow(context = null, machine = mac)
        assertEquals(mac.id, controller.state.value.activeRemoteScreenMachineId)
    }

    @Test fun anOlderHubThatPublishesNoModulesKeepsThem() {
        controller.seedTestStateForTest(live(off))
        publish(older)
        assertOffered(true)
    }

    @Test fun beforeTheFirstHelloTheLastAnswerOfThatHubStands() {
        connect("hub-a")
        assertTrue("A hub never heard from keeps its screens", controller.state.value.screenShareAllowed)
        publish(off)

        connect("hub-a")
        assertFalse(controller.state.value.screenShareAllowed)
        publish(older)
        connect("hub-a")
        assertTrue(controller.state.value.screenShareAllowed)
    }

    @Test fun oneHubsSwitchLeavesAnotherHubsComputersAlone() {
        connect("hub-a")
        publish(off)
        connect("hub-b")
        assertTrue(controller.state.value.screenShareAllowed)
        assertEquals(off, HubModuleFlags.load(app, "hub-a"))
        publish(on)
        connect("hub-a")
        assertFalse(controller.state.value.screenShareAllowed)
    }

    /** The switch takes effect when the default assistant restarts; the socket stays up, so only the roster says so. */
    @Test fun aRosterChangeSwitchesThemWithoutANewHello() {
        controller.seedTestStateForTest(live(on))
        val connection = OkHttpHubConnection(
            config = HubConnectionConfig(hubId = "hub-a", fingerprint = null, token = "tok", endpoints = emptyList(), version = "test"),
            initialNetwork = HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        synchronized(controller.runtimeForTest().hubStorageLock) {
            controller.runtimeForTest().activeLiveConnection = connection
            controller.runtimeForTest().hubCoroutineScope = scope
        }
        val parity = controller.parityCoordinatorForTest()
        parity.extensionsListingOverrideForTest = { ExtensionListing(extensions = emptyList()) }
        fun roster(manager: String) = parity.parseLiveManagersProbe(
            JsonCodec.parseToJsonElement("""{"default":"a","managers":[$manager,$OTHER_MANAGER]}""").jsonObject,
        )
        var answer = roster("""{"id":"a","online":true,"since":"t1","module_features":["modules","module.mail"]}""")
        parity.liveManagersProbeOverrideForTest = { answer }

        controller.dispatchServerEventForTest(ManagersEvent)
        rule.waitUntil(WAIT_MS) { !controller.state.value.screenShareAllowed }

        // While the assistant is away the roster lists no flags for it, which is not an answer.
        answer = roster("""{"id":"a","online":false}""")
        assertNull(answer.defaultManagerModules)

        answer = roster("""{"id":"a","online":true,"since":"t2","module_features":["modules","module.screen-share"]}""")
        controller.dispatchServerEventForTest(ManagersEvent)
        rule.waitUntil(WAIT_MS) { controller.state.value.screenShareAllowed }
    }

    @Test fun aRequestFromOutsideOpensAWindowThatSaysWhy() {
        controller.seedTestStateForTest(live(off))
        val opened = mutableListOf<String>()
        PicoOsHooks.openDetachedRemoteScreenWindowHookForTest = { id, _, _ -> opened.add(id) }
        controller.companionWindowsCoordinatorForTest().handleOpenRemoteScreenIntent(app, mac.id)
        assertEquals(listOf(mac.id), opened)
        assertTrue(controller.state.value.toRemoteScreenWindowSlice(mac.id).screenShareOff)
    }

    @Test fun theSavedLayoutKeepsItsScreenWhileTheModuleIsOff() {
        val saved = SpatialWorkspaceSnapshot(remoteScreenMachineId = mac.id, overviewOpen = true)
        controller.seedTestStateForTest(live(off).copy(savedWorkspace = saved))
        assertTrue(controller.restoreSavedWorkspace(context = null))
        assertNull(controller.state.value.activeRemoteScreenMachineId)
        assertEquals(mac.id, controller.state.value.savedWorkspace?.remoteScreenMachineId)
    }

    @Test fun anOpenWindowEndsItsStreamAndSaysWhyWithoutAConnectButton() {
        controller.seedTestStateForTest(live(on))
        rule.setContent { SpatialInterface { RemoteScreenWindow(controller, boundMachineId = mac.id) } }
        rule.waitUntil(WAIT_MS) { webView() != null }
        val page = webView()
        assertNotNull(page)
        rule.onNodeWithText("Reconnect").assertIsDisplayed()

        publish(off)
        rule.waitForIdle()
        assertNull("The page left the window", webView())
        assertTrue("The stream ended", Shadows.shadowOf(page).wasDestroyCalled())
        rule.onNodeWithText("Screen sharing is turned off on the Persona server").assertIsDisplayed()
        rule.onNodeWithText("Reconnect").assertDoesNotExist()

        publish(on)
        rule.waitUntil(WAIT_MS) { webView() != null }
        rule.onNodeWithText("Screen sharing is turned off on the Persona server").assertDoesNotExist()
    }

    private fun connect(hubId: String) {
        controller.runtimeForTest().appContext = app
        assertTrue(controller.connectionCoordinatorForTest().connectLiveHubForTest(hubId, HUB_URL))
    }

    private fun webView(root: View = rule.activity.window.decorView): WebView? = when (root) {
        is WebView -> root
        is ViewGroup -> (0 until root.childCount).firstNotNullOfOrNull { webView(root.getChildAt(it)) }
        else -> null
    }

    private companion object {
        /** Nothing listens there. */
        const val HUB_URL = "http://127.0.0.1:9"
        const val WAIT_MS = 10_000L
        const val OTHER_MANAGER = """{"id":"b","online":true,"since":"t0","module_features":["modules"]}"""
    }
}
