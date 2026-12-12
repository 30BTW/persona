package persona.core.hub

import java.util.concurrent.LinkedBlockingQueue
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.api.ModelSwitchAllOutcome
import persona.core.contracts.generated.ModelSwitchAllRequest

/**
 * The hub relays Switch all models, its preview included, only to the Manager the request names
 * (server/internal/hub/assistant_models.go): over the app's real connection, a configuration scoped to an assistant names
 * it, the default assistant too, and the pin reads beside it go to the same one.
 */
class ModelSwitchAllManagerTest {
    @Test fun aScopedConfigurationNamesItsAssistantOnTheSwitchAndThePins() = runBlocking {
        val requests = LinkedBlockingQueue<RecordedRequest>()
        val responses = LinkedBlockingQueue<MockResponse>()
        LoopbackHub(api = { request -> requests.add(request); responses.remove() }).use { hub ->
            OkHttpHubConnection(
                HubConnectionConfig(hub.hubId, null, "fixture-device", listOf(hub.endpoint("lan")), "test"),
                HubNetwork("loopback"),
            ).use { connection ->
                withTimeout(8_000) { connection.currentHello.first { it != null } }
                val models = HttpModelConfiguration(connection)
                val preview = ModelSwitchAllRequest(provider = "launcher.claude", followDefaults = true, dryRun = true, expectedRevision = "r1")

                responses.add(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"changed"}"""))
                assertEquals(ModelSwitchAllOutcome.Conflict, models.forManager("assistant").switchAll(preview))
                val named = requests.remove()
                assertEquals("POST /api/v1/model-config/switch-all", "${named.method} ${named.requestUrl?.encodedPath}")
                assertEquals("assistant", named.getHeader(ManagerHeader))

                responses.add(MockResponse().setBody("""{"pins":[],"leads":[]}"""))
                models.forManager("assistant").directionPins()
                assertEquals("assistant", requests.remove().getHeader(ManagerHeader))

                // Unscoped, the request names no one: the hub refuses it, which is why the page always scopes it.
                responses.add(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"changed"}"""))
                models.switchAll(preview)
                assertNull(requests.remove().getHeader(ManagerHeader))
            }
        }
    }
}
