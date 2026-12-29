package persona.core.hub

import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCallSlot
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import java.time.Instant

/**
 * Feeds `device_relay_call` and `device_relay_cancel` from the shared `/api/v1/ws` text hook,
 * routing each frame strictly by its `channel` without ever touching `register_phone.tools` or `tool_call`.
 *
 * A channel that advertises `origin_binding.required` (or is explicitly protected with [requireOriginBinding]) never
 * receives a call or cancel without a valid host-verified origin. Optional legacy channels keep the old unbound path.
 * Cancel ownership additionally pins the manager/installation/generation of the call it targets.
 */
class HubDeviceRelayTransport(
    private val connection: HubConnection,
    expectedDeviceId: String? = null,
    clock: () -> Instant = { Instant.now() },
    activeManagerIds: () -> Set<String>? = { null },
) : DeviceRelayTransport, AutoCloseable {
    private class ChannelQueues {
        val calls = Channel<DeviceRelayCall>(QUEUE_CAPACITY)
        val cancels = Channel<DeviceRelayCancel>(CANCEL_CAPACITY)
    }

    private data class CallKey(val channel: String, val callId: String)

    private class ActiveCall(
        val slot: DeviceRelayCallSlot,
        val installationKey: DeviceRelayOriginBinding.InstallationKey?,
        val socketGeneration: Long?,
        val channelEpoch: Long,
    )

    private val lock = Any()
    private val channels = LinkedHashMap<String, ChannelQueues>()
    private val channelEpochs = HashMap<String, Long>()
    private val registrations = HashMap<String, DeviceRelayChannelRegistration>()
    private val protectedChannels = mutableSetOf<String>()
    private val activeCalls = HashMap<CallKey, ActiveCall>()
    private val expectedDeviceId = expectedDeviceId?.trim()?.takeIf { it.isNotEmpty() }
    private val originVerifier = DeviceRelayOriginVerifier(clock, activeManagerIds)
    private var closed = false

    private fun epochLocked(channel: String): Long = channelEpochs[channel] ?: 0L

    private fun queuesFor(channel: String, createIfMissing: Boolean): ChannelQueues? = synchronized(lock) {
        if (closed) return null
        channels[channel]?.let { return it }
        if (!createIfMissing || channels.size >= MAX_CHANNELS) return null
        ChannelQueues().also { channels[channel] = it }
    }

    override fun callsFor(channel: String): Flow<DeviceRelayCall> {
        requireValidChannel(channel)
        return checkNotNull(queuesFor(channel, createIfMissing = true)) {
            "Cannot open relay channel queue for $channel"
        }.calls.receiveAsFlow()
    }

    override fun cancelsFor(channel: String): Flow<DeviceRelayCancel> {
        requireValidChannel(channel)
        return checkNotNull(queuesFor(channel, createIfMissing = true)) {
            "Cannot open relay cancel queue for $channel"
        }.cancels.receiveAsFlow()
    }

    /** Marks a channel protected even before its first registration frame is sent. */
    override fun requireOriginBinding(channel: String) {
        requireValidChannel(channel)
        synchronized(lock) {
            if (!closed) protectedChannels += channel
        }
    }

    fun accept(message: JsonObject, socketGeneration: Long? = null): Boolean {
        val type = (message["type"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return false
        return when (type) {
            "device_relay_call" -> {
                acceptCall(message, socketGeneration)
                true
            }
            "device_relay_cancel" -> {
                acceptCancel(message, socketGeneration)
                true
            }
            else -> false
        }
    }

    private fun acceptCall(message: JsonObject, socketGeneration: Long?) {
        val channel = (message["channel"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return
        if (!CHANNEL_PATTERN.matches(channel)) return
        val callId = (message["call_id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?.trim()?.takeIf { it.isNotEmpty() } ?: return
        val currentGen = socketGeneration ?: connection.currentHello.value?.generation
        if (connection.requiresSocketGeneration && currentGen == null) return
        val ingressEpoch = synchronized(lock) {
            if (closed) return
            epochLocked(channel)
        }

        val origin = when (val outcome = verifyOrigin(message, channel, CALL_OPERATION, activeCall = null)) {
            is DeviceRelayOriginVerifier.Outcome.Valid -> outcome.origin
            is DeviceRelayOriginVerifier.Outcome.Rejected -> {
                // A call frame still has a hub pending call, so a structured call result is the
                // correct way to finish it. Cancel rejections must not emit a result (below).
                sendError(channel, callId, outcome.code, outcome.message, currentGen, ingressEpoch)
                return
            }
        }
        val deadlineMs = ((message["deadline_ms"] as? JsonPrimitive)?.longOrNull ?: DEFAULT_DEADLINE_MS)
            .coerceIn(MIN_DEADLINE_MS, MAX_DEADLINE_MS)
        val payload = when (val raw = message["payload"]) {
            null, JsonNull -> JsonObject(emptyMap())
            else -> raw as? JsonObject
        }
        if (payload == null) {
            sendError(channel, callId, "invalid_params", "payload must be a JSON object", currentGen, ingressEpoch)
            return
        }
        val callKey = CallKey(channel, callId)
        synchronized(lock) {
            if (closed) return
            if (epochLocked(channel) != ingressEpoch) return
            val queues = channels[channel] ?: run {
                if (channels.size >= MAX_CHANNELS) {
                    sendErrorLocked(
                        channel,
                        callId,
                        "channel_unavailable",
                        "Relay channel limit reached or transport closed",
                        currentGen,
                        ingressEpoch,
                    )
                    return
                }
                ChannelQueues().also { channels[channel] = it }
            }
            val existing = activeCalls[callKey]
            if (
                existing != null &&
                existing.socketGeneration == currentGen &&
                existing.channelEpoch == ingressEpoch &&
                !existing.slot.isFinished &&
                !existing.slot.isCancelled
            ) {
                // Do not clobber an active call's ownership on the same socket generation.
                return
            }
            val slot = DeviceRelayCallSlot(
                channel = channel,
                callId = callId,
                socketGeneration = currentGen,
                installationKey = origin?.installationKey,
                transportEpoch = ingressEpoch,
            )
            val call = DeviceRelayCall(
                channel = channel,
                callId = callId,
                deadlineMs = deadlineMs,
                payload = payload,
                origin = origin,
            ).withSlot(slot)
            if (!queues.calls.trySend(call).isSuccess) {
                slot.markFinished()
                sendErrorLocked(
                    channel,
                    callId,
                    "busy",
                    "Device relay queue is full; retry shortly",
                    currentGen,
                    ingressEpoch,
                )
                return
            }
            existing?.slot?.markFinished()
            activeCalls[callKey] = ActiveCall(
                slot = slot,
                installationKey = origin?.installationKey,
                socketGeneration = currentGen,
                channelEpoch = ingressEpoch,
            )
        }
    }

    private fun acceptCancel(message: JsonObject, socketGeneration: Long?) {
        val channel = (message["channel"] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return
        if (!CHANNEL_PATTERN.matches(channel)) return
        val callId = (message["call_id"] as? JsonPrimitive)?.takeIf { it.isString }?.content
            ?.trim()?.takeIf { it.isNotEmpty() } ?: return
        val currentGen = socketGeneration ?: connection.currentHello.value?.generation
        if (connection.requiresSocketGeneration && currentGen == null) return

        val active = synchronized(lock) {
            activeCalls[CallKey(channel, callId)]?.takeIf { it.socketGeneration == currentGen }
        }
        val origin = when (val outcome = verifyOrigin(message, channel, CANCEL_OPERATION, activeCall = active?.installationKey)) {
            is DeviceRelayOriginVerifier.Outcome.Valid -> outcome.origin
            is DeviceRelayOriginVerifier.Outcome.Rejected -> return
        }
        if (active != null && active.installationKey != null && origin?.installationKey != active.installationKey) {
            // Never answer a rejected cancel with device_relay_result: the hub may still have a
            // pending call with this id, and its first result would complete the legitimate call.
            return
        }
        val reason = (message["reason"] as? JsonPrimitive)?.contentOrNull?.trim().orEmpty().ifEmpty { "caller_cancelled" }
        // Record verified cancellation directly on the accepted call slot so it cannot be dropped by
        // cancel-channel overflow or evicted by unrelated orphan cancels.
        val _ = active?.slot?.markCancelled(reason, origin)
        val queues = queuesFor(channel, createIfMissing = true) ?: return
        val _ = queues.cancels.trySend(
            DeviceRelayCancel(channel = channel, callId = callId, reason = reason, origin = origin),
        )
    }

    /** Rejections have already been sent as structured device results. */
    private fun verifyOrigin(
        message: JsonObject,
        channel: String,
        operation: String,
        activeCall: DeviceRelayOriginBinding.InstallationKey?,
    ): DeviceRelayOriginVerifier.Outcome {
        val rawElement = message["origin_binding"]
        val raw = when (rawElement) {
            null, JsonNull -> null
            is JsonObject -> rawElement
            else -> return DeviceRelayOriginVerifier.Outcome.Rejected(
                "origin_binding_invalid",
                "origin_binding must be a JSON object",
            )
        }
        val required = activeCall != null || originRequired(channel)
        val deviceId = expectedDeviceId ?: synchronized(lock) { registrations[channel]?.deviceId }
        val outcome = originVerifier.verify(raw, required, channel, operation, deviceId)
        return outcome
    }

    private fun originRequired(channel: String): Boolean = synchronized(lock) {
        channel in protectedChannels || registrations[channel]?.originBinding?.required == true
    }

    private fun sendError(
        channel: String,
        callId: String,
        code: String,
        message: String,
        socketGeneration: Long?,
        expectedEpoch: Long,
    ) {
        synchronized(lock) {
            sendErrorLocked(channel, callId, code, message, socketGeneration, expectedEpoch)
        }
    }

    private fun sendErrorLocked(
        channel: String,
        callId: String,
        code: String,
        message: String,
        socketGeneration: Long?,
        expectedEpoch: Long,
    ) {
        if (closed) return
        if (epochLocked(channel) != expectedEpoch) return
        if (connection.requiresSocketGeneration && socketGeneration == null) return
        if (socketGeneration != null && connection.currentHello.value?.generation != socketGeneration) return
        val _ = connection.sendOnGeneration(
            socketGeneration,
            buildJsonObject {
                put("type", "device_relay_result")
                put("channel", channel)
                put("call_id", callId)
                put("ok", false)
                put("result", JsonNull)
                put("error", buildJsonObject {
                    put("code", code)
                    put("message", message)
                })
            },
        )
    }

    override fun register(registration: DeviceRelayChannelRegistration): Boolean {
        requireValidChannel(registration.channel)
        require(registration.deviceId.isNotBlank())
        registration.originBinding?.let { support ->
            require(support.version == 1) { "Unsupported origin binding version" }
        }
        if (!connection.send(registration.toWire())) return false
        synchronized(lock) {
            if (!closed) registrations[registration.channel] = registration
        }
        return true
    }

    override fun unregister(channel: String): Boolean {
        requireValidChannel(channel)
        discardPending(channel)
        synchronized(lock) { registrations.remove(channel) }
        return connection.send(
            buildJsonObject {
                put("type", "device_relay_unregister")
                put("channel", channel)
            },
        )
    }

    override fun result(call: DeviceRelayCall, result: DeviceRelayResult): Boolean {
        requireValidChannel(call.channel)
        require(call.callId.isNotBlank())
        val slot = call.slot ?: return result(call.channel, call.callId, result)
        val callKey = CallKey(call.channel, call.callId)
        val wire = result.toWire(call.channel, call.callId)
        // Hold lock across epoch/slot validation and non-blocking WebSocket enqueue so a concurrent
        // same-socket discardPending() cannot advance the epoch before this frame is queued.
        return synchronized(lock) {
            if (closed) return false
            if (channels[call.channel] == null) return false
            if (epochLocked(call.channel) != slot.transportEpoch) return false
            val current = activeCalls[callKey] ?: return false
            if (current.slot !== slot) return false
            val gen = slot.socketGeneration
            if (connection.requiresSocketGeneration && gen == null) return false
            if (gen != null && connection.currentHello.value?.generation != gen) return false
            activeCalls.remove(callKey)
            slot.markFinished()
            connection.sendOnGeneration(gen, wire)
        }
    }

    override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean {
        requireValidChannel(channel)
        require(callId.isNotBlank())
        val callKey = CallKey(channel, callId)
        val wire = result.toWire(channel, callId)
        return synchronized(lock) {
            if (closed) return false
            val current = activeCalls[callKey]
            val gen = current?.socketGeneration
            if (connection.requiresSocketGeneration && gen == null) return false
            if (gen != null && connection.currentHello.value?.generation != gen) return false
            if (current != null) {
                activeCalls.remove(callKey)
                current.slot.markFinished()
            }
            connection.sendOnGeneration(gen, wire)
        }
    }

    override fun discardPending(channel: String) {
        requireValidChannel(channel)
        val removed = synchronized(lock) {
            channelEpochs[channel] = epochLocked(channel) + 1L
            val queues = channels[channel] ?: return
            while (queues.calls.tryReceive().isSuccess) {
                // Discard queued calls from a previous socket generation.
            }
            while (queues.cancels.tryReceive().isSuccess) {
                // Discard stale cancel frames from a previous socket generation.
            }
            val stale = activeCalls.entries.filter { it.key.channel == channel }.map { it.value.slot }
            activeCalls.keys.removeAll { it.channel == channel }
            stale
        }
        removed.forEach { it.markFinished() }
    }

    override fun close() {
        val (snapshot, removedSlots) = synchronized(lock) {
            closed = true
            registrations.clear()
            protectedChannels.clear()
            channelEpochs.clear()
            val slots = activeCalls.values.map { it.slot }
            activeCalls.clear()
            channels.values.toList().also { channels.clear() } to slots
        }
        removedSlots.forEach { it.markFinished() }
        snapshot.forEach { queues ->
            val _ = queues.calls.close()
            val _ = queues.cancels.close()
        }
    }

    private companion object {
        const val CALL_OPERATION = "device.relay.call"
        const val CANCEL_OPERATION = "device.relay.cancel"
        val CHANNEL_PATTERN = Regex("^[a-z0-9][a-z0-9_-]{0,31}$")
        const val MAX_CHANNELS = 16
        const val QUEUE_CAPACITY = 8
        const val CANCEL_CAPACITY = 32
        const val DEFAULT_DEADLINE_MS = 15_000L
        const val MIN_DEADLINE_MS = 1_000L
        const val MAX_DEADLINE_MS = 60_000L

        fun requireValidChannel(channel: String) {
            require(CHANNEL_PATTERN.matches(channel)) { "Invalid device relay channel: $channel" }
        }
    }
}
