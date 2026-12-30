package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpPushRegistrationTest {
    @Test
    fun registersUnifiedPushDeviceAndParsesDirectRoute() = runBlocking {
        MockWebServer().use { server ->
            server.enqueue(MockResponse().setBody("""{"ok":true,"push":{"route":"direct"}}"""))
            val api = HttpPushRegistration(server.url("/").toString(), "dev-token", OkHttpClient())

            val route = api.register(
                PushDeviceRegistration(
                    deviceId = "android-up-1",
                    name = "GrapheneOS",
                    pushService = PushService.UnifiedPush,
                    pushEndpoint = "https://ntfy.example.com/up_abc123",
                    pushKey = "BFakePublicKeyBase64==",
                    locale = "en",
                ),
            )

            assertEquals(PushRouteStatus(route = "direct"), route)
            val req = server.takeRequest()
            assertEquals("POST", req.method)
            assertEquals("/api/v1/devices", req.path)
            assertEquals("Bearer dev-token", req.getHeader("Authorization"))
            val body = JsonCodec.parseToJsonElement(req.body.readUtf8()).jsonObject
            assertEquals("android-up-1", body["device_id"]?.jsonPrimitive?.content)
            assertEquals("android", body["kind"]?.jsonPrimitive?.content)
            assertEquals("unifiedpush", body["push_service"]?.jsonPrimitive?.content)
            assertEquals("https://ntfy.example.com/up_abc123", body["push_endpoint"]?.jsonPrimitive?.content)
            assertEquals("BFakePublicKeyBase64==", body["push_key"]?.jsonPrimitive?.content)
            assertEquals(listOf("withdraw"), body["features"]?.jsonArray?.map { it.jsonPrimitive.content })
        }
    }

    @Test
    fun registersFcmDeviceAndRelayGrantWithoutFollowingRedirects() = runBlocking {
        MockWebServer().use { relay ->
            relay.enqueue(MockResponse().setBody("""{"grant":"sealed-fcm-grant"}"""))
            val client = OkHttpClient()
            val grantResult = HttpPushRegistration.registerRelayGrant(
                client = client,
                relayUrl = relay.url("/relay").toString(),
                fcmToken = "fcm_token_example_0123456789abcdef",
                topic = "com.example.persona",
            )
            assertEquals(RelayGrantResult.Granted("sealed-fcm-grant"), grantResult)
            val regReq = relay.takeRequest()
            assertEquals("POST", regReq.method)
            assertEquals("/relay/v1/register", regReq.path)
            val regBody = JsonCodec.parseToJsonElement(regReq.body.readUtf8()).jsonObject
            assertEquals("fcm", regBody["service"]?.jsonPrimitive?.content)
            assertEquals("fcm_token_example_0123456789abcdef", regBody["fcm_token"]?.jsonPrimitive?.content)
            assertEquals("com.example.persona", regBody["topic"]?.jsonPrimitive?.content)

            // Redirects must be refused rather than leaking the FCM token to another host.
            relay.enqueue(
                MockResponse()
                    .setResponseCode(301)
                    .addHeader("Location", "https://other.example.com/steal"),
            )
            val redirectResult = HttpPushRegistration.registerRelayGrant(
                client = client,
                relayUrl = relay.url("/relay").toString(),
                fcmToken = "fcm_token_example_0123456789abcdef",
                topic = "com.example.persona",
            )
            assertTrue(redirectResult is RelayGrantResult.Failed)
            assertEquals("301 https://other.example.com/steal", (redirectResult as RelayGrantResult.Failed).detail)

            // Relay 403 surfaces its error message.
            relay.enqueue(MockResponse().setResponseCode(403).setBody("""{"error":"topic not served"}"""))
            val errResult = HttpPushRegistration.registerRelayGrant(
                client = client,
                relayUrl = relay.url("/relay").toString(),
                fcmToken = "fcm_token_example_0123456789abcdef",
                topic = "com.example.other",
            )
            assertEquals(RelayGrantResult.Failed("403 topic not served"), errResult)
        }
    }

    @Test
    fun cancelsRegistrationWhenPairingChanges() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpPushRegistration(server.url("/").toString(), "dev-token", OkHttpClient()) { false }
            try {
                val _ = api.register(
                    PushDeviceRegistration(
                        deviceId = "android-1",
                        name = "Pixel",
                        pushService = PushService.Fcm,
                        pushToken = "fcm_token_example_0123456789abcdef",
                    ),
                )
                fail("expected CancellationException when pairing changed")
            } catch (_: CancellationException) {
                assertEquals(0, server.requestCount)
            }
        }
    }
}
