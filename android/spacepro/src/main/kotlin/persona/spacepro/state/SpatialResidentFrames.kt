package persona.spacepro.state

import kotlinx.coroutines.CoroutineScope
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.platform.WearingStateReport
import persona.spacepro.ui.PopupItem

/**
 * The socket frames the headset sends for the hub's alert arbitration (`server/internal/hub/headset_presence.go`).
 * Field names and values are the hub's; `TestXRKotlinFramesHoldThePhone` feeds the same literals to the hub.
 */
internal object SpatialResidentFrames {
    const val PRESENCE_FEATURE = "xr_presence_v1"
    const val FORM_FACTOR = "xr"
    private const val CARD_SURFACE = "headset_card"

    /** What the user did with a card. [Deferred] ends the hub's hold without ringing the phone. */
    enum class Engagement(val wire: String) { Shown("shown"), Engaged("engaged"), Deferred("deferred") }

    fun wearingState(report: WearingStateReport, seq: Long, canPresent: Boolean): JsonObject = buildJsonObject {
        put("type", "wearing_state")
        put("state", report.state)
        put("can_present", canPresent)
        put("seq", seq)
        put("ttl_ms", report.ttlMs)
        put("source", report.source)
    }

    /** `created_at` is left out when unknown: an empty string would make the hub drop the whole frame. */
    fun interactionSeen(item: PopupItem, engagement: Engagement): JsonObject = buildJsonObject {
        put("type", "interaction_seen")
        put("interaction_id", item.id)
        item.createdAt?.let { put("created_at", it) }
        put("surface", CARD_SURFACE)
        put("engagement", engagement.wire)
    }
}

/** What the connection layer tells the resident assistant about one hub connection. */
internal interface SpatialResidentHubLink {
    fun onConnectionCreated(connection: OkHttpHubConnection, deviceId: String?, hubGen: Long, hubScope: CoroutineScope)

    /** Every new socket, after `client_hello`: the hub knows nothing about this device's state yet. */
    fun onSocketReady(connection: OkHttpHubConnection, hubGen: Long)

    /** The pending interactions in the app state are the hub's current ones. */
    fun onSnapshotReady(hubGen: Long)
}
