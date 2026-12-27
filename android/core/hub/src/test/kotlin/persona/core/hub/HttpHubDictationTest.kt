package persona.core.hub

import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

class HttpHubDictationTest {
    @Test fun availabilityIsReadOnlyWhenAskedForAndFollowsTheHubsSettings() = runBlocking {
        val reads = AtomicInteger()
        var mode = "auto"
        LoopbackHub(api = { request ->
            assertEquals("/api/v1/assistant", request.path)
            reads.incrementAndGet()
            MockResponse().setBody("""{"dictation_transcription_mode":"$mode","dictation_transcription_ready":true}""")
        }).use { hub ->
            OkHttpHubConnection(HubConnectionConfig(hub.hubId, null, "fixture-device", listOf(hub.endpoint("lan")), "test"),
                HubNetwork("loopback")).use { connection ->
                val scope = CoroutineScope(Dispatchers.Default + Job())
                try {
                    withTimeout(8000) { connection.currentHello.first { it != null } }
                    val dictation = HttpHubDictation(connection, scope)
                    assertFalse(dictation.available.value)
                    assertEquals("Settings were read with no page to dictate on", 0, reads.get())
                    val page = scope.launch { dictation.available.collect {} }
                    withTimeout(8000) { dictation.available.first { it } }
                    mode = "device"
                    hub.socket!!.send("""{"type":"assistant_settings"}""")
                    withTimeout(8000) { dictation.available.first { !it } }
                    page.cancel()
                } finally {
                    scope.cancel()
                }
            }
        }
    }
}
