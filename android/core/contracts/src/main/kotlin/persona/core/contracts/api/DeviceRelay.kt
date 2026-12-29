package persona.core.contracts.api

import kotlinx.coroutines.flow.Flow
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import java.time.Instant

/** Hub-authenticated manager identity (`DeviceRelayManagerID` in the extension schema). */
@Serializable
@JvmInline
value class DeviceRelayManagerID(val raw: String) {
    override fun toString(): String = raw
}

/** Anonymous per-installation pseudonym (`DeviceRelayInstallationID`). */
@Serializable
@JvmInline
value class DeviceRelayInstallationID(val raw: String) {
    override fun toString(): String = raw
}

/** Paired relay device identity (`DeviceRelayDeviceID`). */
@Serializable
@JvmInline
value class DeviceRelayDeviceID(val raw: String) {
    override fun toString(): String = raw
}

/**
 * One origin-binding version a relay channel supports. `required = true` means the phone accepts calls on that channel
 * only with a fresh origin verified by the hub; older channels omit the object and keep their unbound behavior.
 */
data class DeviceRelayOriginSupport(
    val version: Int = 1,
    val required: Boolean = false,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("version", version)
        put("required", required)
    }
}

/**
 * Host-issued origin of one targeted relay operation, forwarded only after the hub authenticated the manager's proof
 * and checked the exact channel, device, operation and named scope. The opaque payload never supplies these fields.
 */
data class DeviceRelayOriginBinding(
    val version: Int,
    val managerId: DeviceRelayManagerID,
    val installationId: DeviceRelayInstallationID,
    val installationGeneration: Long,
    val channel: String,
    val deviceId: DeviceRelayDeviceID,
    val operation: String,
    val scope: String,
    val issuedAt: Instant,
    val expiresAt: Instant,
) {
    /** Local authorization and cursor state belongs to exactly this installation epoch. */
    val installationKey: InstallationKey
        get() = InstallationKey(managerId, installationId, installationGeneration)

    data class InstallationKey(
        val managerId: DeviceRelayManagerID,
        val installationId: DeviceRelayInstallationID,
        val installationGeneration: Long,
    )
}

data class DeviceRelayChannelRegistration(
    val channel: String,
    val protocolVersion: Int = 1,
    val deviceId: String,
    val deviceName: String,
    val platform: String = "android",
    val appVersion: String = "",
    val meta: JsonObject = JsonObject(emptyMap()),
    val originBinding: DeviceRelayOriginSupport? = null,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("type", "device_relay_register")
        put("channel", channel)
        put("protocol_version", protocolVersion)
        put("device_id", deviceId)
        put("device_name", deviceName)
        put("platform", platform)
        if (appVersion.isNotEmpty()) {
            put("app_version", appVersion)
        }
        put("meta", meta)
        originBinding?.let { put("origin_binding", it.toWire()) }
    }
}

/**
 * Per-call runtime slot attached when a transport accepts a [DeviceRelayCall].
 *
 * Records verified cancellation directly on the accepted call instance (immune to global orphan-cancel eviction
 * and independent cancel-channel overflow) and fences result emission/cleanup to the accepted socket generation
 * and transport epoch.
 */
class DeviceRelayCallSlot(
    val channel: String,
    val callId: String,
    val socketGeneration: Long? = null,
    val installationKey: DeviceRelayOriginBinding.InstallationKey? = null,
    val transportEpoch: Long = 0L,
) {
    private val lock = Any()
    private var cancelled: Boolean = false
    private var cancelReason: String? = null
    private var cancelListener: ((String) -> Unit)? = null
    private var finished: Boolean = false

    val isCancelled: Boolean get() = synchronized(lock) { cancelled }
    val isFinished: Boolean get() = synchronized(lock) { finished }
    val cancellationReason: String? get() = synchronized(lock) { cancelReason }

    /**
     * Marks this accepted call cancelled after verifying the cancel frame's origin binding.
     * Protected slots ([installationKey] != null) reject missing or mismatched installation origins.
     */
    fun markCancelled(reason: String, origin: DeviceRelayOriginBinding? = null): Boolean {
        val expectedKey = installationKey
        if (expectedKey != null) {
            if (origin == null || origin.installationKey != expectedKey) return false
            if (origin.channel != channel || origin.operation != "device.relay.cancel") return false
        }
        val normalized = reason.trim().ifEmpty { "caller_cancelled" }
        val listener = synchronized(lock) {
            if (finished || cancelled) return false
            cancelled = true
            cancelReason = normalized
            cancelListener
        }
        listener?.invoke(normalized)
        return true
    }

    /** Returns the cancellation reason if this slot was cancelled for [expectedKey], or null otherwise. */
    fun cancelledReasonFor(expectedKey: DeviceRelayOriginBinding.InstallationKey): String? = synchronized(lock) {
        if (cancelled && installationKey == expectedKey) cancelReason ?: "caller_cancelled" else null
    }

    /**
     * Atomically checks cancellation and registers an immediate in-flight cancel listener.
     * Returns the cancellation reason if already cancelled (listener is not retained), or null if active.
     */
    fun attachCancelListener(
        expectedKey: DeviceRelayOriginBinding.InstallationKey?,
        onCancel: (String) -> Unit,
    ): String? = synchronized(lock) {
        if (expectedKey != null && installationKey != expectedKey) return null
        if (cancelled) return cancelReason ?: "caller_cancelled"
        if (finished) return null
        cancelListener = onCancel
        null
    }

    /** Detaches any cancel listener and prevents later transitions once the call completes or resets. */
    fun markFinished() {
        synchronized(lock) {
            finished = true
            cancelListener = null
        }
    }
}

data class DeviceRelayCall(
    val channel: String,
    val callId: String,
    val deadlineMs: Long,
    val payload: JsonObject,
    val origin: DeviceRelayOriginBinding? = null,
) {
    /** Alias matching the frame's `origin_binding` field name. */
    val originBinding: DeviceRelayOriginBinding? get() = origin

    /**
     * Transport-attached runtime slot for direct per-call cancellation and socket-generation fencing.
     * Held outside the primary constructor so wire-field value equality stays unchanged.
     */
    var slot: DeviceRelayCallSlot? = null
        private set

    fun withSlot(slot: DeviceRelayCallSlot): DeviceRelayCall = copy().also { it.slot = slot }
}

data class DeviceRelayCancel(
    val channel: String,
    val callId: String,
    val reason: String,
    val origin: DeviceRelayOriginBinding? = null,
) {
    val originBinding: DeviceRelayOriginBinding? get() = origin
}

data class DeviceRelayError(
    val code: String,
    val message: String,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("code", code)
        put("message", message)
    }
}

data class DeviceRelayResult(
    val ok: Boolean,
    val result: JsonObject? = null,
    val error: DeviceRelayError? = null,
) {
    fun toWire(channel: String, callId: String): JsonObject = buildJsonObject {
        put("type", "device_relay_result")
        put("channel", channel)
        put("call_id", callId)
        put("ok", ok)
        put("result", result ?: JsonNull)
        put("error", error?.toWire() ?: JsonNull)
    }

    companion object {
        fun ok(result: JsonObject): DeviceRelayResult =
            DeviceRelayResult(ok = true, result = result, error = null)

        fun error(code: String, message: String): DeviceRelayResult =
            DeviceRelayResult(ok = false, result = null, error = DeviceRelayError(code, message))
    }
}

/**
 * Generic named relay channel transport bound to the same authenticated `/api/v1/ws` connection
 * and pairing generation as [HubConnection].
 */
interface DeviceRelayTransport {
    fun callsFor(channel: String): Flow<DeviceRelayCall>
    fun cancelsFor(channel: String): Flow<DeviceRelayCancel>
    fun discardPending(channel: String)
    fun register(registration: DeviceRelayChannelRegistration): Boolean
    fun unregister(channel: String): Boolean
    fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean

    /** Sends a result fenced to the exact accepted [call] instance and its socket generation when supported. */
    fun result(call: DeviceRelayCall, result: DeviceRelayResult): Boolean =
        result(call.channel, call.callId, result)

    /** Protects a channel before registration when the transport supports mandatory origins. */
    fun requireOriginBinding(channel: String) = Unit
}
