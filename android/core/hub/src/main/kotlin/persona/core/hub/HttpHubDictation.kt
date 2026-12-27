package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.mapLatest
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.stateIn
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.AssistantSettingsChangedEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubDictation

/**
 * [HubDictation] on a paired hub's [connection], for the assistant the app shows. The settings are read only while a
 * page that dictates is on screen, and again when the hub reconnects, the assistant changes or its settings do.
 */
class HttpHubDictation(
    private val connection: OkHttpHubConnection,
    private val scope: CoroutineScope,
) : HubDictation {
    @OptIn(ExperimentalCoroutinesApi::class)
    override val available: StateFlow<Boolean> = combine(
        connection.currentHello,
        connection.route.map { it?.endpoint?.url }.distinctUntilChanged(),
        AssistantManagerChoice.current,
        connection.events.filter { it is AssistantSettingsChangedEvent && !it.isSidebarUpdate }.map { }.onStart { emit(Unit) },
    ) { hello, url, _, _ -> hello != null && url != null }
        .mapLatest { online -> online && read() }
        .stateIn(scope, SharingStarted.WhileSubscribed(5_000), false)

    private suspend fun read(): Boolean = try {
        connection.request("/api/v1/assistant").use { response ->
            hubDictationAvailable(JsonCodec.parseToJsonElement(response.body?.string().orEmpty()) as? JsonObject)
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        false // The phone's own recognizer works without the hub.
    }

    override fun open(listener: HubDictation.Listener): HubDictation.Stream = HubDictationPump(scope, listener, ::config).also { it.start() }

    private fun config(): HubDictationConfig? = connection.route.value?.let { route ->
        HubDictationConfig(route.endpoint.url, connection.token, connection.http.client)
    }
}

/**
 * Whether dictation goes to the hub, from `GET /api/v1/assistant`: any mode but `device`, once a transcription service
 * is ready. A hub without the fields never does. The iPhone decides the same way (`HubDictationWire.available`).
 */
internal fun hubDictationAvailable(assistant: JsonObject?): Boolean {
    val mode = (assistant?.get("dictation_transcription_mode") as? JsonPrimitive)?.contentOrNull
    return (mode == "auto" || mode == "hub") && (assistant["dictation_transcription_ready"] as? JsonPrimitive)?.booleanOrNull == true
}
