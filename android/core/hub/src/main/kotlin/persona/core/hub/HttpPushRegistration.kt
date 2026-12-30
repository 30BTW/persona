package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec

enum class PushService(val wire: String) {
    Fcm("fcm"),
    UnifiedPush("unifiedpush"),
}

data class PushDeviceRegistration(
    val deviceId: String,
    val name: String,
    val kind: String = "android",
    val pushService: PushService,
    val pushToken: String = "",
    val pushEndpoint: String = "",
    val topic: String = "",
    val relayUrl: String = "",
    val relayGrant: String = "",
    val relayError: String = "",
    val pushKey: String = "",
    val locale: String = "",
    val features: List<String> = listOf("withdraw"),
)

data class PushRouteStatus(
    val route: String,
    val reason: String? = null,
    val detail: String? = null,
)

sealed class RelayGrantResult {
    data class Granted(val grant: String) : RelayGrantResult()
    data class Failed(val detail: String) : RelayGrantResult()
}

/**
 * Registers an Android device's push route (FCM through the push relay, or UnifiedPush direct)
 * with the paired hub (`POST /api/v1/devices`) and exchanges FCM tokens for relay grants
 * (`POST <relay>/v1/register`).
 */
class HttpPushRegistration(
    baseUrl: String,
    private val token: String,
    client: OkHttpClient,
    private val isCurrent: () -> Boolean = { true },
) {
    private val base = baseUrl.toHttpUrl()
    private val http = client.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .retryOnConnectionFailure(false)
        .build()

    suspend fun register(registration: PushDeviceRegistration): PushRouteStatus? {
        require(registration.deviceId.isNotBlank()) { "deviceId is required" }
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val body = buildJsonObject {
            put("device_id", registration.deviceId)
            if (registration.name.isNotBlank()) put("name", registration.name)
            if (registration.kind.isNotBlank()) put("kind", registration.kind)
            put("push_service", registration.pushService.wire)
            if (registration.pushToken.isNotBlank()) put("push_token", registration.pushToken)
            if (registration.pushEndpoint.isNotBlank()) put("push_endpoint", registration.pushEndpoint)
            if (registration.topic.isNotBlank()) put("topic", registration.topic)
            if (registration.relayUrl.isNotBlank()) put("relay_url", registration.relayUrl)
            if (registration.relayGrant.isNotBlank()) put("relay_grant", registration.relayGrant)
            if (registration.relayError.isNotBlank()) put("relay_error", registration.relayError)
            if (registration.pushKey.isNotBlank()) put("push_key", registration.pushKey)
            if (registration.locale.isNotBlank()) put("locale", registration.locale)
            if (registration.features.isNotEmpty()) {
                put("features", JsonArray(registration.features.distinct().map(::JsonPrimitive)))
            }
        }
        val url = base.hubUrl("/api/v1").newBuilder().addPathSegment("devices").build()
        val request = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .post(body.toString().toRequestBody(JSON_MEDIA_TYPE))
            .build()
        val data = http.newCall(request).awaitResponse().use { response ->
            if (!isCurrent()) throw CancellationException("Pairing changed")
            if (!response.isSuccessful) throw HubFailure.from(response)
            val text = response.body?.string().orEmpty()
            if (text.isBlank()) JsonObject(emptyMap()) else JsonCodec.parseToJsonElement(text).jsonObject
        }
        val push = data["push"] as? JsonObject ?: return null
        val route = (push["route"] as? JsonPrimitive)?.contentOrNull ?: return null
        return PushRouteStatus(
            route = route,
            reason = (push["reason"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank),
            detail = (push["detail"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank),
        )
    }

    companion object {
        private val JSON_MEDIA_TYPE = "application/json".toMediaType()

        /**
         * Exchanges an Android FCM registration token for an opaque grant at `<relayUrl>/v1/register`.
         * Never follows redirects so the token cannot be forwarded to an unintended host.
         */
        suspend fun registerRelayGrant(
            client: OkHttpClient,
            relayUrl: String,
            fcmToken: String,
            topic: String,
        ): RelayGrantResult {
            val trimmed = relayUrl.trim().trimEnd('/')
            if (trimmed.isEmpty() || fcmToken.isBlank() || topic.isBlank()) {
                return RelayGrantResult.Failed("missing relay url, token or topic")
            }
            val noRedirectClient = client.newBuilder()
                .followRedirects(false)
                .followSslRedirects(false)
                .retryOnConnectionFailure(false)
                .build()
            val body = buildJsonObject {
                put("service", PushService.Fcm.wire)
                put("fcm_token", fcmToken)
                put("topic", topic)
            }
            val request = try {
                Request.Builder()
                    .url("$trimmed/v1/register")
                    .post(body.toString().toRequestBody(JSON_MEDIA_TYPE))
                    .build()
            } catch (failure: IllegalArgumentException) {
                return RelayGrantResult.Failed(failure.message ?: "invalid relay url")
            }
            return try {
                noRedirectClient.newCall(request).awaitResponse().use { response ->
                    val code = response.code
                    if (code in 300..399) {
                        val location = response.header("Location").orEmpty()
                        return RelayGrantResult.Failed(
                            if (location.isNotEmpty()) "$code $location" else "$code redirect refused",
                        )
                    }
                    val text = response.body?.string().orEmpty()
                    val obj = runCatching {
                        if (text.isBlank()) null else JsonCodec.parseToJsonElement(text).jsonObject
                    }.getOrNull()
                    if (code == 200) {
                        val grant = (obj?.get("grant") as? JsonPrimitive)?.contentOrNull.orEmpty()
                        if (grant.isNotEmpty()) RelayGrantResult.Granted(grant)
                        else RelayGrantResult.Failed("200 missing grant")
                    } else {
                        val error = (obj?.get("error") as? JsonPrimitive)?.contentOrNull.orEmpty()
                        RelayGrantResult.Failed(if (error.isNotEmpty()) "$code $error" else "$code")
                    }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Exception) {
                RelayGrantResult.Failed(failure.message ?: failure.javaClass.simpleName)
            }
        }
    }
}
