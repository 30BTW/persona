package persona.android.di

import android.Manifest
import android.app.Notification
import android.app.NotificationManager
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.NetworkInfo
import androidx.arch.core.executor.ArchTaskExecutor
import androidx.arch.core.executor.TaskExecutor
import androidx.test.core.app.ApplicationProvider
import java.security.Security
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowNetworkCapabilities
import org.robolectric.shadows.ShadowNetworkInfo
import persona.android.PersonaApp
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.api.SessionsRepository
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.data.StoredScope
import persona.core.data.addPairedHub
import persona.platform.notify.Notifier

/**
 * A phone paired with two hubs of its own, each with its own word on what the lock screen may show. A request is drawn by the
 * word of the hub it is from, whichever hub is selected in the app. Two made-up hubs answer on this machine; the runtime, the
 * settings and the notifier are the app's.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class, shadows = [ShadowConnectionRuntimePersonaApp::class])
class GroupNotificationSettingsTest {
    private val app: PersonaApp = ApplicationProvider.getApplicationContext()
    private val manager = app.getSystemService(NotificationManager::class.java)
    private var runtime: ConnectionRuntime? = null

    @Before fun setUpRuntime() {
        Security.addProvider(FakeAndroidKeyStoreProvider())
        ArchTaskExecutor.getInstance().setDelegate(object : TaskExecutor() {
            override fun executeOnDiskIO(runnable: Runnable) = runnable.run()
            override fun executeOnMainThread(runnable: Runnable) = runnable.run()
            override fun postToMainThread(runnable: Runnable) = runnable.run()
            override fun isMainThread() = true
        })
        val network = app.getSystemService(ConnectivityManager::class.java)
        shadowOf(network).setActiveNetworkInfo(ShadowNetworkInfo.newInstance(
            NetworkInfo.DetailedState.CONNECTED, ConnectivityManager.TYPE_WIFI, 0, true, NetworkInfo.State.CONNECTED))
        val capabilities = ShadowNetworkCapabilities.newInstance()
        shadowOf(capabilities).addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
        shadowOf(network).setNetworkCapabilities(network.activeNetwork, capabilities)
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    @After fun closeRuntime() {
        runtime?.groups?.value?.forEach { it.close() }
        runtime?.let { runBlocking { it.dataStore.close() } }
        ArchTaskExecutor.getInstance().setDelegate(null)
        Security.removeProvider("AndroidKeyStore")
        app.scope.cancel()
    }

    private class Hub(val id: String, @Volatile var lockDetails: Boolean) : AutoCloseable {
        @Volatile var answers = true
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl!!.encodedPath) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"$id"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"$id","features":[],"endpoints":[]}""")
                        }
                    })
                    "/api/v1/devices/device-$id/prefs" -> if (!answers) MockResponse().setResponseCode(503) else MockResponse().setBody("""{"input":true,"done":"long","lock_details":$lockDetails}""")
                    else -> MockResponse().setResponseCode(404)
                }
            }
            start()
        }
        override fun close() = server.shutdown()
    }

    /** The first hub is the primary group and the selected one; the second's ids carry [WORK] in the merged lists. */
    private fun paired(home: Boolean, work: Boolean, block: suspend (WiredDeviceSettings, Notifier, workHub: Hub) -> Unit) = runBlocking {
        Hub("home-hub", home).use { homeHub -> Hub("work-hub", work).use { workHub ->
            val parent = CoroutineScope(SupervisorJob() + Dispatchers.IO)
            val store = HubDataStore(app, parent) { _, _ -> error("The fixture only writes pairing data") }
            try {
                for ((at, hub) in listOf(homeHub to "g00000001", workHub to WORK).withIndex()) {
                    val scope = store.storeHub(HubCredentials(hub.first.server.url("/").toString(), hub.first.id, null, emptyList(), "test-token", deviceId = "device-${hub.first.id}"))
                    store.change { it.addPairedHub(StoredScope.of(scope), null, at + 1L) { hub.second } }
                }
            } finally { store.close(); parent.cancel() }
            val runtime = ConnectionRuntime(app).also { runtime = it }
            val wired = WiredDeviceSettings(app, runtime, StoredTranslationSettings(app.getSharedPreferences("group-notifications-test", 0)))
            runtime.start()
            runtime.settled()
            // Both hubs' own words are read, the selected one's kept.
            withTimeout(10_000) {
                assertEquals(home, wired.preferences.first { it != null }!!.lockDetails)
                while (runCatching { wired.refreshPreferencesForCatchUp() }.getOrNull()?.mapValues { it.value.lockDetails } != mapOf(null to home, WORK to work)) delay(20)
            }
            val sessions = object : SessionsRepository {
                override val machines = MutableStateFlow<List<Machine>>(emptyList())
                override val sessions = MutableStateFlow<List<Session>>(emptyList())
                override suspend fun refresh() = Unit
            }
            block(wired, Notifier(app, sessions, wired), workHub)
        } }
    }

    private fun ask(machine: String, title: String?) = Interaction("q-$machine", machineId = machine, sessionId = "side", sessionTitle = title, kind = "permission",
        summary = "Made-up words", createdAt = "2026-12-30T09:00:00Z", bot = SessionBot("b-1", "Helper"))
    private fun shown(machine: String): Pair<String, Int> = manager.activeNotifications.single { it.tag == "interaction:q-$machine" }.notification
        .let { it.extras.getCharSequence(Notification.EXTRA_TITLE).toString() to it.visibility }

    @Test fun aRenamedRequestOfAHubThatHidesDetailsStaysHiddenWhileTheSelectedHubShowsThem() = paired(home = true, work = false) { settings, notifier, _ ->
        for ((machine, group) in listOf("mac" to null, "studio~$WORK" to WORK)) notifier.postInteraction(ask(machine, "Trip"), false, settings.refreshPreferencesForGroup(group))
        assertEquals("Trip" to Notification.VISIBILITY_PUBLIC, shown("mac"))
        assertEquals("Trip" to Notification.VISIBILITY_PRIVATE, shown("studio~$WORK"))
        for (title in listOf("Paint", null)) {
            notifier.retitle(listOf(ask("mac", title), ask("studio~$WORK", title)))
            assertEquals((title ?: "Helper") to Notification.VISIBILITY_PUBLIC, shown("mac"))
            assertEquals((title ?: "Helper") to Notification.VISIBILITY_PRIVATE, shown("studio~$WORK"))
        }
    }

    @Test fun detailsComeBackOnlyByTheWordOfTheRequestsOwnHub() = paired(home = false, work = true) { settings, notifier, work ->
        val machine = "studio~$WORK"
        notifier.postInteraction(ask(machine, "Trip"), false, settings.refreshPreferencesForGroup(WORK))
        assertEquals("Trip" to Notification.VISIBILITY_PUBLIC, shown(machine))
        notifier.retitle(listOf(ask(machine, "Paint")))
        assertEquals("its hub allows them", "Paint" to Notification.VISIBILITY_PUBLIC, shown(machine))
        // It hides them by now, set from another device: this phone has not heard of it before it asks.
        work.lockDetails = false
        notifier.retitle(listOf(ask(machine, "Colors")))
        assertEquals("Colors" to Notification.VISIBILITY_PRIVATE, shown(machine))
        // It cannot be asked: the title is gone all the same.
        work.lockDetails = true
        work.answers = false
        notifier.retitle(listOf(ask(machine, null)))
        assertEquals("Helper" to Notification.VISIBILITY_PRIVATE, shown(machine))
    }

    @Test fun whatIsAtHandIsOnlyTheSelectedHubs() = paired(home = true, work = false) { settings, _, _ ->
        assertEquals(true, settings.knownPreferences(null)?.lockDetails)
        assertEquals(null, settings.knownPreferences(WORK))
        assertEquals("no such hub", null, settings.knownPreferences("gffffffff"))
        runtime!!.hubGroups.select(WORK)
        withTimeout(10_000) {
            while (true) {
                val known = settings.knownPreferences(WORK)
                assertEquals("never the other hub's", false, known?.lockDetails == true)
                if (known != null) break
                delay(5)
            }
        }
        assertEquals(null, settings.knownPreferences(null))
    }

    private companion object { const val WORK = "g0a1b2c3d" }
}
