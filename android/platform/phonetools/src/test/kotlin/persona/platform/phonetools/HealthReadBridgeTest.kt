package persona.platform.phonetools

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.onCompletion
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCallSlot
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayDeviceID
import persona.core.contracts.api.DeviceRelayInstallationID
import persona.core.contracts.api.DeviceRelayManagerID
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import java.time.Instant
import java.util.Random

class HealthReadBridgeTest {
    private val now = Instant.parse("2026-12-23T12:00:00Z")
    private val installation = "i".repeat(32)
    private val deviceId = "dev_phone"

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1, Hello()))
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private class FakeTransport : DeviceRelayTransport {
        val calls = MutableSharedFlow<DeviceRelayCall>(extraBufferCapacity = 32)
        val cancels = MutableSharedFlow<DeviceRelayCancel>(extraBufferCapacity = 128)
        val registrations = mutableListOf<DeviceRelayChannelRegistration>()
        val results = mutableListOf<DeviceRelayResult>()
        val resultsByCallId = mutableMapOf<String, MutableList<DeviceRelayResult>>()
        val resultWaiters = mutableMapOf<String, CompletableDeferred<DeviceRelayResult>>()
        var protectedChannel: String? = null
        var discardPendingCalls = 0
        @Volatile var onDiscardPending: (() -> Unit)? = null
        @Volatile var onResult: ((String) -> Unit)? = null

        override fun callsFor(channel: String) = calls
        override fun cancelsFor(channel: String) = cancels
        override fun discardPending(channel: String) {
            discardPendingCalls++
            onDiscardPending?.invoke()
        }
        override fun register(registration: DeviceRelayChannelRegistration): Boolean {
            registrations += registration
            return true
        }
        override fun unregister(channel: String): Boolean = true
        override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean {
            onResult?.invoke(callId)
            results += result
            resultsByCallId.getOrPut(callId) { mutableListOf() } += result
            resultWaiters.remove(callId)?.complete(result)
            return true
        }
        override fun requireOriginBinding(channel: String) {
            protectedChannel = channel
        }
    }

    /**
     * Models HubDeviceRelayTransport's two buffered channels plus per-call accepted slots and generation-fenced
     * result delivery, with a test gate to force cancel-before-call scheduling or cancel-channel overflow.
     */
    private class DualQueueTransport(
        private val currentGeneration: () -> Long? = { 1L },
    ) : DeviceRelayTransport {
        private val lock = Any()
        val callQueue = Channel<DeviceRelayCall>(Channel.UNLIMITED)
        val cancelQueue = Channel<DeviceRelayCancel>(Channel.UNLIMITED)
        val callGate = MutableStateFlow(true)
        var simulateCancelQueueOverflow = false
        val resultsByCallId = mutableMapOf<String, MutableList<DeviceRelayResult>>()
        val resultGenerationsByCallId = mutableMapOf<String, MutableList<Long?>>()
        val registrations = mutableListOf<DeviceRelayChannelRegistration>()
        var discardPendingCalls = 0
        val activeCallCollectors = java.util.concurrent.atomic.AtomicInteger(0)
        val maxConcurrentCallCollectors = java.util.concurrent.atomic.AtomicInteger(0)
        @Volatile var onFirstCallCollectorExit: (suspend () -> Unit)? = null
        private val firstExitArmed = java.util.concurrent.atomic.AtomicBoolean(true)
        private var epoch: Long = 0L
        private val activeSlots = mutableMapOf<String, DeviceRelayCallSlot>()

        fun enqueueCall(call: DeviceRelayCall): DeviceRelayCall {
            val gen = currentGeneration()
            val slot = synchronized(lock) {
                val created = DeviceRelayCallSlot(
                    channel = call.channel,
                    callId = call.callId,
                    socketGeneration = gen,
                    installationKey = call.origin?.installationKey,
                    transportEpoch = epoch,
                )
                activeSlots[call.callId] = created
                created
            }
            val slotted = call.withSlot(slot)
            assertTrue(callQueue.trySend(slotted).isSuccess)
            return slotted
        }

        fun enqueueCancel(cancel: DeviceRelayCancel, now: Instant? = null): Boolean {
            val origin = cancel.origin
            val activeSlot = synchronized(lock) {
                activeSlots[cancel.callId]?.takeIf { it.socketGeneration == currentGeneration() }
            }
            val validOrigin = origin != null &&
                origin.channel == cancel.channel &&
                origin.operation == "device.relay.cancel" &&
                (now == null || origin.expiresAt.isAfter(now))
            if (validOrigin && activeSlot != null) {
                val _ = activeSlot.markCancelled(cancel.reason, origin)
            }
            if (simulateCancelQueueOverflow) return true
            return cancelQueue.trySend(cancel).isSuccess
        }

        fun registrationCount(): Int = synchronized(lock) { registrations.size }

        fun resultsFor(callId: String): List<DeviceRelayResult> =
            synchronized(lock) { resultsByCallId[callId].orEmpty().toList() }

        fun resultGenerationsFor(callId: String): List<Long?> =
            synchronized(lock) { resultGenerationsByCallId[callId].orEmpty().toList() }

        fun hasActiveSlot(callId: String, expectedKey: DeviceRelayOriginBinding.InstallationKey? = null): Boolean =
            synchronized(lock) {
                val slot = activeSlots[callId] ?: return false
                expectedKey == null || slot.installationKey == expectedKey
            }

        override fun callsFor(channel: String): Flow<DeviceRelayCall> =
            callQueue.receiveAsFlow()
                .onStart {
                    val active = activeCallCollectors.incrementAndGet()
                    maxConcurrentCallCollectors.accumulateAndGet(active, ::maxOf)
                }
                .onEach { callGate.first { open -> open } }
                .onCompletion {
                    val hook = onFirstCallCollectorExit
                    if (hook != null && firstExitArmed.compareAndSet(true, false)) {
                        kotlinx.coroutines.withContext(kotlinx.coroutines.NonCancellable) {
                            hook()
                        }
                    }
                    activeCallCollectors.decrementAndGet()
                }

        override fun cancelsFor(channel: String): Flow<DeviceRelayCancel> = cancelQueue.receiveAsFlow()

        override fun discardPending(channel: String) {
            synchronized(lock) {
                discardPendingCalls++
                epoch++
                activeSlots.values.forEach { it.markFinished() }
                activeSlots.clear()
                while (callQueue.tryReceive().isSuccess) {
                    // Drain queued calls from previous session.
                }
                while (cancelQueue.tryReceive().isSuccess) {
                    // Drain queued cancels from previous session.
                }
            }
        }

        override fun register(registration: DeviceRelayChannelRegistration): Boolean {
            synchronized(lock) { registrations += registration }
            return true
        }
        override fun unregister(channel: String): Boolean = true
        override fun result(call: DeviceRelayCall, result: DeviceRelayResult): Boolean {
            val slot = call.slot ?: return result(call.channel, call.callId, result)
            synchronized(lock) {
                if (epoch != slot.transportEpoch) return false
                val current = activeSlots[call.callId] ?: return false
                if (current !== slot) return false
                val expectedGen = slot.socketGeneration
                if (expectedGen != null && currentGeneration() != expectedGen) return false
                activeSlots.remove(call.callId)
                slot.markFinished()
                resultsByCallId.getOrPut(call.callId) { mutableListOf() } += result
                resultGenerationsByCallId.getOrPut(call.callId) { mutableListOf() } += expectedGen
                return true
            }
        }

        override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean {
            synchronized(lock) {
                activeSlots.remove(callId)?.markFinished()
                resultsByCallId.getOrPut(callId) { mutableListOf() } += result
                resultGenerationsByCallId.getOrPut(callId) { mutableListOf() } += currentGeneration()
                return true
            }
        }
    }

    private class FakeGateway : HealthReadGateway {
        var service = HealthServiceState.AVAILABLE
        var granted: Set<String> = HealthReadType.all.map { it.readPermission }.toSet()
        var summaryValues: Map<HealthReadType, Double?> = HealthReadType.all.associateWith { 1.0 }
        var recordHandler: suspend (HealthReadType, Instant, Instant, Int, String?) -> HealthRecordBatch =
            { _, _, _, _, token -> HealthRecordBatch(emptyList(), token?.let { "next-$it" }) }
        var tokenHandler: suspend (HealthReadType) -> String = { "${it.wire}-token-1" }
        var changeHandler: suspend (HealthReadType, String) -> HealthChangeBatch =
            { type, token -> HealthChangeBatch(emptyList(), token, false) }
        var workoutHandler: suspend (Instant, Instant, Int, String?) -> HealthWorkoutBatch =
            { _, _, _, token -> HealthWorkoutBatch(emptyList(), token) }
        var summaryReads = 0
        var recordReads = 0

        override suspend fun serviceState() = service
        override suspend fun grantedPermissions() = granted
        override suspend fun summary(type: HealthReadType, start: Instant, end: Instant): Double? {
            summaryReads++
            return summaryValues[type]
        }
        override suspend fun readRecords(
            type: HealthReadType,
            start: Instant,
            end: Instant,
            limit: Int,
            pageToken: String?,
        ): HealthRecordBatch {
            recordReads++
            return recordHandler(type, start, end, limit, pageToken)
        }
        override suspend fun createChangesToken(type: HealthReadType) = tokenHandler(type)
        override suspend fun readChanges(type: HealthReadType, token: String) = changeHandler(type, token)
        override suspend fun readWorkouts(start: Instant, end: Instant, limit: Int, pageToken: String?) =
            workoutHandler(start, end, limit, pageToken)
    }

    private fun origin(
        manager: String = "mgr-a",
        installationId: String = installation,
        generation: Long = 42,
        device: String = deviceId,
        channel: String = "health-read",
        operation: String = "device.relay.call",
        issuedAt: Instant = now.minusSeconds(5),
        expiresAt: Instant = now.plusSeconds(60),
    ) = DeviceRelayOriginBinding(
        version = 1,
        managerId = DeviceRelayManagerID(manager),
        installationId = DeviceRelayInstallationID(installationId),
        installationGeneration = generation,
        channel = channel,
        deviceId = DeviceRelayDeviceID(device),
        operation = operation,
        scope = "device.relay:$channel",
        issuedAt = issuedAt,
        expiresAt = expiresAt,
    )

    private fun cancelOrigin(
        manager: String = "mgr-a",
        installationId: String = installation,
        generation: Long = 42,
        device: String = deviceId,
        channel: String = "health-read",
        issuedAt: Instant = now,
        expiresAt: Instant = now.plusSeconds(15),
    ) = origin(
        manager = manager,
        installationId = installationId,
        generation = generation,
        device = device,
        channel = channel,
        operation = "device.relay.cancel",
        issuedAt = issuedAt,
        expiresAt = expiresAt,
    )

    private fun cancelFrame(
        id: String = "dr_1",
        reason: String = "caller_cancelled",
        origin: DeviceRelayOriginBinding? = cancelOrigin(),
        channel: String = "health-read",
    ) = DeviceRelayCancel(channel = channel, callId = id, reason = reason, origin = origin)

    private fun payload(
        op: String = "capabilities",
        protocolVersion: Int? = 1,
        types: List<String>? = null,
        limit: Int? = null,
        cursor: String? = null,
        start: String? = null,
        end: String? = null,
        device: String? = null,
        extra: Map<String, String> = emptyMap(),
    ): JsonObject = buildJsonObject {
        if (protocolVersion != null) put("protocol_version", protocolVersion)
        put("op", op)
        if (types != null) put("types", buildJsonArray { types.forEach { add(JsonPrimitive(it)) } })
        if (limit != null) put("limit", limit)
        if (cursor != null) put("cursor", cursor)
        if (start != null) put("start", start)
        if (end != null) put("end", end)
        if (device != null) put("device_id", device)
        extra.forEach { (key, value) -> put(key, value) }
    }

    private fun call(
        payload: JsonObject,
        id: String = "dr_1",
        origin: DeviceRelayOriginBinding? = origin(),
        deadlineMs: Long = 10_000,
    ) = DeviceRelayCall("health-read", id, deadlineMs, payload, origin)

    private fun bridge(
        transport: DeviceRelayTransport = FakeTransport(),
        connection: FakeConnection = FakeConnection(),
        gateway: FakeGateway = FakeGateway(),
        foreground: () -> Boolean = { true },
        online: () -> Boolean = { true },
        scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.Default),
        clock: () -> Instant = { now },
    ): HealthReadBridge = HealthReadBridge(
        transport = transport,
        connection = connection,
        deviceId = deviceId,
        deviceName = "Test Phone",
        appVersion = "1.0",
        gateway = gateway,
        scope = scope,
        foreground = foreground,
        online = online,
        now = clock,
    )

    private fun DeviceRelayResult.code(): String? = error?.code
    private fun DeviceRelayResult.json(): JsonObject = requireNotNull(result)

    private fun record(
        id: String,
        type: HealthReadType,
        start: Instant,
        value: Double = 1.0,
    ) = HealthRecordItem(id, type, start, start.plusSeconds(60), value, "com.example.health")

    @Test fun capabilitiesAreExplicitAndReadOnly() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        val result = bridge.handleCall(call(payload()))
        assertTrue(result.ok)
        val json = result.json()
        assertEquals(1L, json.getValue("protocol_version").jsonPrimitive.content.toLong())
        assertEquals(listOf(1), json.getValue("protocol_versions").jsonArray.map { it.jsonPrimitive.content.toInt() })
        assertEquals("granted", json.getValue("permission").jsonPrimitive.content)
        assertEquals("ready", json.getValue("availability").jsonPrimitive.content)
        assertEquals(now.toString(), json.getValue("snapshot_at").jsonPrimitive.content)
        val types = json.getValue("types").jsonArray
        assertEquals(6, types.size)
        assertTrue(types.all { it.jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict() })
        assertTrue(types.all { !it.jsonObject.getValue("write").jsonPrimitive.content.toBooleanStrict() })
        bridge.close()
    }

    @Test fun deniedAndUnavailableStatesNeverBecomeEmptySuccess() = runBlocking {
        val gateway = FakeGateway().apply { granted = emptySet() }
        val bridge = bridge(gateway = gateway)
        val denied = bridge.handleCall(call(payload()))
        assertTrue(denied.ok)
        assertEquals("unknown", denied.json().getValue("permission").jsonPrimitive.content)
        assertEquals("permission_required", denied.json().getValue("availability").jsonPrimitive.content)

        gateway.granted = setOf(HealthReadType.STEPS.readPermission)
        val partial = bridge.handleCall(call(payload(), id = "partial-capabilities"))
        assertTrue(partial.ok)
        assertEquals("granted", partial.json().getValue("permission").jsonPrimitive.content)
        assertEquals("ready", partial.json().getValue("availability").jsonPrimitive.content)
        val types = partial.json().getValue("types").jsonArray.associateBy {
            it.jsonObject.getValue("type").jsonPrimitive.content
        }
        assertTrue(types.getValue("steps").jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict())
        assertFalse(types.getValue("workout").jsonObject.getValue("read").jsonPrimitive.content.toBooleanStrict())
        assertTrue("per-type permission belongs in read, not an undecoded extra",
            "granted" !in types.getValue("steps").jsonObject)
        val grantedRead = bridge.handleCall(call(payload("records", types = listOf("steps")), id = "partial-steps"))
        assertTrue("a granted type must not be blocked by other denied types", grantedRead.ok)

        val records = bridge.handleCall(call(payload("records", types = listOf("steps", "distance"))))
        assertEquals("permission_required", records.code())

        gateway.service = HealthServiceState.MISSING
        val missing = bridge.handleCall(call(payload("records", types = listOf("steps"))))
        assertEquals("unavailable", missing.code())
        bridge.close()

        val background = bridge(foreground = { false })
        assertEquals("unavailable", background.handleCall(call(payload("records"))).code())
        background.close()
        val offline = bridge(online = { false })
        assertEquals("unavailable", offline.handleCall(call(payload("records"))).code())
        offline.close()
    }

    @Test fun requestValidationRejectsWritesUnknownsAndExcessBounds() = runBlocking {
        val bridge = bridge()
        val cases = listOf(
            payload(protocolVersion = null) to "unsupported",
            payload(protocolVersion = 2) to "unsupported",
            payload(op = "delete_everything") to "write_denied",
            payload(op = "summaries", extra = mapOf("samples" to "[]")) to "write_denied",
            payload(op = "unknown") to "unsupported",
            payload(limit = 101) to "invalid_query",
            payload(limit = -1) to "invalid_query",
            payload(types = listOf("blood_pressure")) to "invalid_query",
            payload(types = listOf("steps", "steps")) to "invalid_query",
            payload(extra = mapOf("manager_id" to "spoof")) to "invalid_query",
            payload(start = now.toString(), end = now.minusSeconds(1).toString()) to "invalid_query",
            payload(start = now.minusSeconds(367 * 86400).toString(), end = now.toString()) to "invalid_query",
            payload(device = "dev_other") to "invalid_query",
        )
        for ((index, case) in cases.withIndex()) {
            val result = bridge.handleCall(call(case.first, id = "dr_$index"))
            assertEquals("case $index", case.second, result.code())
        }
        bridge.close()
    }

    @Test fun missingOrExpiredOriginIsRejectedBeforeTheGateway() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        assertEquals("origin_binding_required", bridge.handleCall(call(payload(), origin = null)).code())
        assertEquals(
            "origin_binding_invalid",
            bridge.handleCall(call(payload(), origin = origin(generation = 0))).code(),
        )
        assertEquals(
            "origin_binding_invalid",
            bridge.handleCall(call(payload(), origin = origin(device = "other"))).code(),
        )
        val expired = origin().copy(expiresAt = now.minusSeconds(1))
        assertEquals("origin_binding_expired", bridge.handleCall(call(payload(), origin = expired)).code())
        bridge.close()
    }

    @Test fun summariesAreBoundedAndCursorPagedWithoutReaggregating() = runBlocking {
        val gateway = FakeGateway()
        gateway.summaryValues = HealthReadType.all.associateWith { 1.0 }
        val bridge = bridge(gateway = gateway)
        val first = bridge.handleCall(call(payload("summaries", limit = 2), id = "s1"))
        assertTrue(first.ok)
        assertEquals(2, first.json().getValue("items").jsonArray.size)
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        assertEquals(6, gateway.summaryReads)

        // Go normalizeQuery sends fresh default start/end on a cursor-only continuation. They differ from the
        // first page's frozen window by a few seconds and must not be treated as an illegal window change.
        val normalizedStart = now.minusSeconds(30L * 86400L - 5L).toString()
        val normalizedEnd = now.plusSeconds(5).toString()
        val second = bridge.handleCall(call(payload("summaries", limit = 2, cursor = cursor,
            start = normalizedStart, end = normalizedEnd), id = "s2"))
        assertTrue(second.ok)
        assertEquals(2, second.json().getValue("items").jsonArray.size)
        assertTrue(second.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertEquals(cursor, second.json().getValue("next_cursor").jsonPrimitive.content)
        assertEquals("the remaining summary page comes from the frozen first snapshot", 6, gateway.summaryReads)

        val third = bridge.handleCall(call(payload("summaries", limit = 2, cursor = cursor), id = "s3"))
        assertEquals(2, third.json().getValue("items").jsonArray.size)
        assertFalse(third.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertNull(third.json()["next_cursor"])
        bridge.close()
    }

    @Test fun recordsMergeTypesStablyAndHonorLimit() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        gateway.recordHandler = { type, _, _, _, _ ->
            val items = when (type) {
                HealthReadType.STEPS -> listOf(record("b", type, t), record("a", type, t.plusSeconds(10)))
                HealthReadType.DISTANCE -> listOf(record("c", type, t), record("d", type, t.plusSeconds(20)))
                else -> emptyList()
            }
            HealthRecordBatch(items, null)
        }
        val bridge = bridge(gateway = gateway)
        val request = payload("records", types = listOf("steps", "distance"), limit = 2)
        val first = bridge.handleCall(call(request, id = "r1"))
        assertTrue(first.ok)
        assertEquals(listOf("b", "c"), first.json().getValue("items").jsonArray.map {
            it.jsonObject.getValue("id").jsonPrimitive.content
        })
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())

        val second = bridge.handleCall(call(payload("records", types = listOf("steps", "distance"), limit = 2, cursor = cursor), id = "r2"))
        assertEquals(listOf("a", "d"), second.json().getValue("items").jsonArray.map {
            it.jsonObject.getValue("id").jsonPrimitive.content
        })
        assertFalse(second.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        bridge.close()
    }

    @Test fun changesEstablishBaselineThenReturnUpsertsAndTombstones() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        var token = "token-1"
        gateway.tokenHandler = { token }
        gateway.changeHandler = { type, requested ->
            assertEquals(token, requested)
            token = "token-2"
            HealthChangeBatch(
                items = listOf(
                    HealthChangeItem(type, "upsert", record("r1", type, t), null, t),
                    HealthChangeItem(type, "delete", null, "gone", null),
                ),
                nextChangesToken = token,
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c1"))
        assertTrue(baseline.ok)
        assertEquals(0, baseline.json().getValue("items").jsonArray.size)
        assertTrue(baseline.json().getValue("baseline").jsonPrimitive.content.toBooleanStrict())
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content

        val changes = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c2"))
        assertTrue(changes.ok)
        val items = changes.json().getValue("items").jsonArray
        assertEquals(listOf("upsert", "delete"), items.map { it.jsonObject.getValue("op").jsonPrimitive.content })
        assertEquals("gone", items[1].jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content)
        assertNotNull(changes.json()["next_cursor"])
        bridge.close()
    }

    @Test fun changePollAcceptsUpsertsAfterTheOriginalQueryEnd() = runBlocking {
        val gateway = FakeGateway()
        val originalEnd = now
        val futureModifiedAt = originalEnd.plusSeconds(3_600)
        gateway.changeHandler = { type, _ ->
            HealthChangeBatch(
                items = listOf(
                    HealthChangeItem(
                        type = type,
                        op = "upsert",
                        record = record("later", type, futureModifiedAt),
                        deletedRecordId = null,
                        changedAt = futureModifiedAt,
                    ),
                ),
                nextChangesToken = "next-token",
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(
            call(payload("changes", types = listOf("steps"), end = originalEnd.toString()), id = "cf1"),
        )
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content

        val polled = bridge.handleCall(
            call(payload("changes", types = listOf("steps"), cursor = cursor), id = "cf2"),
        )
        assertTrue(polled.ok)
        val items = polled.json().getValue("items").jsonArray
        assertEquals(1, items.size)
        assertEquals("later", items.single().jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content)
        bridge.close()
    }

    @Test fun changesPagesAdvanceByChangeTokensWithoutRestartingTheSnapshot() = runBlocking {
        val gateway = FakeGateway()
        val t = now.minusSeconds(3600)
        var changeReads = 0
        gateway.changeHandler = { type, _ ->
            changeReads++
            HealthChangeBatch(
                items = listOf("c3", "c1", "c2").map { id ->
                    HealthChangeItem(type, "upsert", record(id, type, t), null, t)
                },
                nextChangesToken = "next-token",
                hasMore = false,
            )
        }
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c0"))
        var cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content
        val ids = mutableListOf<String>()

        for (page in 1..3) {
            val response = bridge.handleCall(
                call(payload("changes", types = listOf("steps"), limit = 1, cursor = cursor), id = "c$page"),
            )
            assertTrue(response.ok)
            val items = response.json().getValue("items").jsonArray
            assertEquals(1, items.size)
            ids += items.single().jsonObject.getValue("record").jsonObject.getValue("id").jsonPrimitive.content
            cursor = response.json().getValue("next_cursor").jsonPrimitive.content
        }
        assertEquals(listOf("c1", "c2", "c3"), ids)
        assertEquals("one native change read fills the bounded pending buffer", 1, changeReads)
        bridge.close()
    }

    @Test fun expiredChangeTokenIsExplicitAndInvalidatesTheCursor() = runBlocking {
        val gateway = FakeGateway()
        val bridge = bridge(gateway = gateway)
        val baseline = bridge.handleCall(call(payload("changes", types = listOf("steps")), id = "c1"))
        val cursor = baseline.json().getValue("next_cursor").jsonPrimitive.content
        gateway.changeHandler = { _, _ -> throw HealthCursorExpiredException("expired") }

        val expired = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c2"))
        assertEquals("cursor_expired", expired.code())
        assertTrue(expired.error?.message?.contains("restart") == true)

        val reused = bridge.handleCall(call(payload("changes", types = listOf("steps"), cursor = cursor), id = "c3"))
        assertEquals("cursor_expired", reused.code())
        bridge.close()
    }

    @Test fun cursorsAndAuthorizationAreIsolatedByInstallationEpoch() = runBlocking {
        val transport = FakeTransport()
        val bridge = bridge(transport = transport)
        val first = bridge.handleCall(call(payload("summaries", limit = 1), id = "i1"))
        val cursor = first.json().getValue("next_cursor").jsonPrimitive.content
        val key = origin().installationKey
        assertEquals("granted" to "ready", bridge.authorizationFor(key))

        val otherInstallation = bridge.handleCall(
            call(payload("summaries", limit = 1, cursor = cursor), id = "i2", origin = origin(installationId = "j".repeat(32))),
        )
        assertEquals("cursor_expired", otherInstallation.code())

        val reinstalled = bridge.handleCall(
            call(payload("summaries", limit = 1, cursor = cursor), id = "i3", origin = origin(generation = 43)),
        )
        assertEquals("cursor_expired", reinstalled.code())
        assertNull("old generation authorization state must be removed", bridge.authorizationFor(key))
        assertNotNull(bridge.authorizationFor(origin(generation = 43).installationKey))
        bridge.close()
    }

    @Test fun workoutsUseBoundedPagesAndRejectOtherTypes() = runBlocking {
        val gateway = FakeGateway()
        gateway.workoutHandler = { _, _, limit, token ->
            assertEquals(2, limit)
            val item = buildJsonObject {
                put("id", "w1")
                put("start", now.minusSeconds(60).toString())
                put("end", now.toString())
                put("duration", 60.0)
            }
            HealthWorkoutBatch(listOf(item), if (token == null) "page-2" else null)
        }
        val bridge = bridge(gateway = gateway)
        val first = bridge.handleCall(call(payload("workouts", types = listOf("workout"), limit = 2)))
        assertEquals(1, first.json().getValue("items").jsonArray.size)
        assertTrue(first.json().getValue("has_more").jsonPrimitive.content.toBooleanStrict())
        assertEquals("invalid_query", bridge.handleCall(call(payload("workouts", types = listOf("steps")))).code())
        bridge.close()
    }

    @Test fun manifestAddsNoWriteOrBackgroundHealthAccess() {
        val manifest = java.io.File("src/main/AndroidManifest.xml").readText()
        assertFalse(manifest.contains("android.permission.health.WRITE_"))
        assertFalse(manifest.contains("READ_HEALTH_DATA_IN_BACKGROUND"))
        assertFalse(manifest.contains("android.permission.health.READ_HEALTH_DATA_HISTORY"))
    }

    @Test fun localDeadlineReleasesTheReadAndAllowsTheNextCall() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val entered = CompletableDeferred<Unit>()
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                entered.complete(Unit)
                awaitCancellation()
            }
        }
        val bridge = bridge(transport = transport, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }

        val timedOutResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_timeout"] = timedOutResult
        transport.calls.emit(
            call(payload("records", types = listOf("steps")), id = "dr_timeout", deadlineMs = 50),
        )
        withTimeout(2_000) { entered.await() }
        assertEquals("unavailable", withTimeout(2_000) { timedOutResult.await() }.code())

        gateway.recordHandler = { _, _, _, _, _ -> HealthRecordBatch(emptyList(), null) }
        val retryResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_retry"] = retryResult
        transport.calls.emit(call(payload("records", types = listOf("steps")), id = "dr_retry"))
        assertTrue(withTimeout(2_000) { retryResult.await() }.ok)

        bridge.close()
        scope.cancel()
    }

    @Test fun cancelAndDisconnectCancelInFlightReadsAndClearState() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val connection = FakeConnection()
        val entered = CompletableDeferred<Unit>()
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                entered.complete(Unit)
                awaitCancellation()
            }
        }
        val bridge = bridge(transport = transport, connection = connection, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }
        assertEquals("health-read", transport.protectedChannel)
        assertEquals(true, transport.registrations.single().originBinding?.required)

        val result = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_cancel"] = result
        transport.calls.emit(call(payload("records", types = listOf("steps")), id = "dr_cancel"))
        withTimeout(2_000) { entered.await() }
        transport.cancels.emit(cancelFrame(id = "dr_cancel", reason = "caller_cancelled"))
        val cancelled = withTimeout(2_000) { result.await() }
        assertEquals("cancelled", cancelled.code())

        // Populate per-installation state, then drop the socket: all state is cleared.
        val capResult = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_cap"] = capResult
        transport.calls.emit(call(payload(), id = "dr_cap"))
        withTimeout(2_000) { capResult.await() }
        assertNotNull(bridge.authorizationFor(origin().installationKey))
        connection.currentHello.value = null
        withTimeout(2_000) {
            while (bridge.authorizationFor(origin().installationKey) != null) kotlinx.coroutines.delay(10)
        }
        bridge.close()
        scope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun earlyCancelViaQueueBeforeCallPreventsReadFromStarting() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val gateway = FakeGateway()
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()

        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_early", reason = "caller_cancelled")))
        runCurrent()
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_early")))
        runCurrent()

        assertEquals("early cancel must block HealthReadGateway invocation", 0, gateway.recordReads)
        val results = transport.resultsByCallId["dr_early"].orEmpty()
        assertEquals("early cancel must emit exactly one terminal result", 1, results.size)
        assertEquals("cancelled", results.single().code())
        assertEquals(0, bridge.pendingCancelCount())
        assertEquals(0, bridge.inFlightCount())

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun bufferedDualQueueEarlyCancelWithCallGatePreventsReadFromStarting() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = DualQueueTransport()
        val gateway = FakeGateway()
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        transport.callGate.value = false
        bridge.start()
        runCurrent()

        // Hub PR #49106 enqueues call before cancel; the two Android queues can still deliver cancel first.
        assertTrue(transport.callQueue.trySend(call(payload("records", types = listOf("steps")), id = "dr_race")).isSuccess)
        assertTrue(transport.cancelQueue.trySend(cancelFrame(id = "dr_race", reason = "timeout")).isSuccess)
        runCurrent()
        assertEquals(0, gateway.recordReads)
        assertEquals(1, bridge.pendingCancelCount())

        // Release the call queue after the cancel collector already consumed the cancel frame.
        transport.callGate.value = true
        runCurrent()

        assertEquals("call cancelled before registration must never reach gateway", 0, gateway.recordReads)
        val results = transport.resultsByCallId["dr_race"].orEmpty()
        assertEquals(1, results.size)
        assertEquals("cancelled", results.single().code())
        assertEquals(0, bridge.pendingCancelCount())
        assertEquals(0, bridge.inFlightCount())

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun protectedAutoCancelWithFreshTtlInterceptsSlowCallBeforeReadStarts() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = DualQueueTransport()
        val gateway = FakeGateway()
        var clockNow = now
        val bridge = bridge(
            transport = transport,
            gateway = gateway,
            scope = bridgeScope,
            clock = { clockNow },
        )
        transport.callGate.value = false
        bridge.start()
        runCurrent()

        // Call queued at T0 with a 10s origin TTL; before the call collector runs, hub times out at T0+15s
        // and emits a protected auto-cancel reusing the same installation identity with a fresh 15s TTL.
        val queuedCall = call(
            payload("records", types = listOf("steps")),
            id = "dr_fresh_auto_cancel",
            origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(10)),
        )
        assertTrue(transport.callQueue.trySend(queuedCall).isSuccess)

        clockNow = now.plusSeconds(15)
        val freshTimeoutCancel = cancelFrame(
            id = "dr_fresh_auto_cancel",
            reason = "timeout",
            origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(15)),
        )
        assertTrue(transport.cancelQueue.trySend(freshTimeoutCancel).isSuccess)
        runCurrent()
        assertEquals(1, bridge.pendingCancelCount())

        transport.callGate.value = true
        runCurrent()
        assertEquals(0, gateway.recordReads)
        assertEquals(listOf("cancelled"), transport.resultsByCallId["dr_fresh_auto_cancel"]?.map { it.code() })
        assertEquals(0, bridge.pendingCancelCount())
        assertEquals(0, bridge.inFlightCount())

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun inFlightCancelViaQueueImmediatelyReleasesActiveReadAndMutex() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val entered = CompletableDeferred<Unit>()
        val exited = CompletableDeferred<Unit>()
        var blockReads = true
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                if (blockReads) {
                    entered.complete(Unit)
                    try {
                        awaitCancellation()
                    } finally {
                        exited.complete(Unit)
                    }
                } else {
                    HealthRecordBatch(emptyList(), null)
                }
            }
        }
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()

        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_active")))
        runCurrent()
        assertTrue("active read should have started", entered.isCompleted)
        assertEquals(1, bridge.inFlightCount())

        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_active", reason = "timeout")))
        runCurrent()

        assertTrue("active read must exit immediately upon cancel", exited.isCompleted)
        val cancelledResults = transport.resultsByCallId["dr_active"].orEmpty()
        assertEquals(1, cancelledResults.size)
        assertEquals("cancelled", cancelledResults.single().code())
        assertEquals(0, bridge.inFlightCount())
        assertEquals(0, bridge.pendingCancelCount())

        // The installation mutex must be released so the next call completes cleanly.
        blockReads = false
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_next")))
        runCurrent()
        val nextResults = transport.resultsByCallId["dr_next"].orEmpty()
        assertEquals(1, nextResults.size)
        assertTrue(nextResults.single().ok)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun outOfOrderConcurrentCallsDoNotCrossCancelOrPolluteReusedIds() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val releaseCallA = CompletableDeferred<Unit>()
        val enteredCallA = CompletableDeferred<Unit>()
        val otherInstallation = "j".repeat(32)
        val gateway = FakeGateway().apply {
            recordHandler = { type, _, _, _, _ ->
                if (type == HealthReadType.STEPS) {
                    enteredCallA.complete(Unit)
                    releaseCallA.await()
                }
                HealthRecordBatch(emptyList(), null)
            }
        }
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()

        // Early cancel dr_b before dr_b arrives, and start dr_a concurrently.
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_b", reason = "caller_cancelled")))
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_a")))
        runCurrent()
        assertTrue(enteredCallA.isCompleted)

        // A valid cancel from a DIFFERENT installation must not cancel dr_a or dr_c.
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_a", origin = cancelOrigin(installationId = otherInstallation)),
            ),
        )
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_c", origin = cancelOrigin(installationId = otherInstallation)),
            ),
        )
        runCurrent()
        assertTrue("foreign installation cancel must not touch dr_a", transport.resultsByCallId["dr_a"].isNullOrEmpty())

        // Deliver dr_b (must be intercepted with 0 extra gateway reads) and dr_c (different installation, unaffected).
        val readsBeforeB = gateway.recordReads
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("distance")), id = "dr_b")))
        assertTrue(
            transport.calls.tryEmit(
                call(
                    payload("records", types = listOf("distance")),
                    id = "dr_c",
                    origin = origin(installationId = installation),
                ),
            ),
        )
        runCurrent()

        assertEquals("dr_b must be intercepted without touching gateway", "cancelled", transport.resultsByCallId["dr_b"]?.single()?.code())
        // dr_c shares the same installation mutex as dr_a, so release dr_a and verify both dr_a and dr_c succeed.
        assertEquals(readsBeforeB, gateway.recordReads)
        releaseCallA.complete(Unit)
        runCurrent()

        assertEquals(1, transport.resultsByCallId["dr_a"]?.size)
        assertTrue(transport.resultsByCallId["dr_a"]!!.single().ok)
        assertEquals(1, transport.resultsByCallId["dr_c"]?.size)
        assertTrue(transport.resultsByCallId["dr_c"]!!.single().ok)

        // After dr_b's early cancel was consumed, reusing dr_b must execute cleanly without pollution.
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("distance")), id = "dr_b")))
        runCurrent()
        val reusedResults = transport.resultsByCallId["dr_b"].orEmpty()
        assertEquals(2, reusedResults.size)
        assertEquals("cancelled", reusedResults[0].code())
        assertTrue("reused call id after consumption must succeed", reusedResults[1].ok)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun duplicateAndDelayedCancelsAreIdempotent() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val gateway = FakeGateway()
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()

        // Duplicate early cancels collapse into a single ledger entry and produce one cancelled result.
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_dup", reason = "caller_cancelled")))
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_dup", reason = "timeout")))
        runCurrent()
        assertEquals(1, bridge.pendingCancelCount())

        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_dup")))
        runCurrent()
        assertEquals(0, gateway.recordReads)
        assertEquals(1, transport.resultsByCallId["dr_dup"]?.size)
        assertEquals("cancelled", transport.resultsByCallId["dr_dup"]!!.single().code())
        assertEquals(0, bridge.pendingCancelCount())

        // Delayed cancel after already cancelled emits no extra result.
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_dup", reason = "timeout")))
        runCurrent()
        assertEquals(1, transport.resultsByCallId["dr_dup"]?.size)

        // Completed call followed by delayed cancel emits no second result and does not affect later calls.
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_done")))
        runCurrent()
        assertEquals(1, transport.resultsByCallId["dr_done"]?.size)
        assertTrue(transport.resultsByCallId["dr_done"]!!.single().ok)

        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_done", reason = "caller_cancelled")))
        runCurrent()
        assertEquals(1, transport.resultsByCallId["dr_done"]?.size)

        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_after")))
        runCurrent()
        assertEquals(1, transport.resultsByCallId["dr_after"]?.size)
        assertTrue(transport.resultsByCallId["dr_after"]!!.single().ok)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun pendingCancelsAreBoundedByCapacityAndPrunedByTtl() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val gateway = FakeGateway()
        var clockNow = now
        val bridge = bridge(
            transport = transport,
            gateway = gateway,
            scope = bridgeScope,
            clock = { clockNow },
        )
        bridge.start()
        runCurrent()

        val overflowCount = HealthReadBridge.MAX_PENDING_CANCELS + 25
        for (i in 0 until overflowCount) {
            assertTrue(
                transport.cancels.tryEmit(
                    cancelFrame(
                        id = "dr_orphan_$i",
                        origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(30)),
                    ),
                ),
            )
        }
        runCurrent()
        assertEquals(
            "pending cancel ledger must stay bounded at MAX_PENDING_CANCELS",
            HealthReadBridge.MAX_PENDING_CANCELS,
            bridge.pendingCancelCount(),
        )

        // Oldest evicted entry no longer intercepts its call; newest retained entry still intercepts.
        assertTrue(
            transport.calls.tryEmit(
                call(
                    payload("records", types = listOf("steps")),
                    id = "dr_orphan_0",
                    origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(30)),
                ),
            ),
        )
        assertTrue(
            transport.calls.tryEmit(
                call(
                    payload("records", types = listOf("steps")),
                    id = "dr_orphan_${overflowCount - 1}",
                    origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(30)),
                ),
            ),
        )
        runCurrent()
        assertTrue("evicted oldest orphan must execute normally", transport.resultsByCallId["dr_orphan_0"]!!.single().ok)
        assertEquals(
            "newest retained early cancel must still intercept",
            "cancelled",
            transport.resultsByCallId["dr_orphan_${overflowCount - 1}"]!!.single().code(),
        )
        assertEquals(1, gateway.recordReads)

        // Advance clock past TTL: all remaining orphan entries must expire and be pruned.
        clockNow = clockNow.plusSeconds(31)
        assertEquals(0, bridge.pendingCancelCount())
        val survivingId = "dr_orphan_${overflowCount - 2}"
        assertTrue(
            transport.calls.tryEmit(
                call(
                    payload("records", types = listOf("steps")),
                    id = survivingId,
                    origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(30)),
                ),
            ),
        )
        runCurrent()
        assertTrue("expired pending cancel must not intercept later call", transport.resultsByCallId[survivingId]!!.single().ok)
        assertEquals(2, gateway.recordReads)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun stopCloseAndReconnectClearPendingCancelsAndInFlightState() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val connection = FakeConnection()
        val entered = CompletableDeferred<Unit>()
        val exited = CompletableDeferred<Unit>()
        var blockReads = true
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                if (blockReads) {
                    entered.complete(Unit)
                    try {
                        awaitCancellation()
                    } finally {
                        exited.complete(Unit)
                    }
                } else {
                    HealthRecordBatch(emptyList(), null)
                }
            }
        }
        val bridge = bridge(
            transport = transport,
            connection = connection,
            gateway = gateway,
            scope = bridgeScope,
        )
        // Idempotent concurrent/repeated start only registers once per session.
        bridge.start()
        bridge.start()
        runCurrent()
        assertEquals(1, transport.registrations.size)

        // Populate authorization state, one pending early cancel, and one active read.
        assertTrue(transport.calls.tryEmit(call(payload(), id = "dr_cap_before_stop")))
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_stale_before_stop")))
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_active_before_stop")))
        runCurrent()
        assertTrue(entered.isCompleted)
        assertEquals(1, bridge.pendingCancelCount())
        assertEquals(1, bridge.inFlightCount())
        assertNotNull(bridge.authorizationFor(origin().installationKey))

        val discardsBeforeStop = transport.discardPendingCalls
        bridge.stop()
        runCurrent()
        assertTrue("stop() must cancel the in-flight read immediately", exited.isCompleted)
        assertEquals(0, bridge.pendingCancelCount())
        assertEquals(0, bridge.inFlightCount())
        assertNull(bridge.authorizationFor(origin().installationKey))
        assertTrue(transport.discardPendingCalls > discardsBeforeStop)
        assertTrue(
            "stopped session must not leak a stale result after stop()",
            transport.resultsByCallId["dr_active_before_stop"].isNullOrEmpty(),
        )

        // Restarting after stop() starts a clean session with no stale pending cancel.
        blockReads = false
        bridge.start()
        runCurrent()
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_stale_before_stop")))
        runCurrent()
        assertTrue(
            "pending cancel cleared by stop() must not affect restarted session",
            transport.resultsByCallId["dr_stale_before_stop"]!!.single().ok,
        )

        // Reconnect clears pending cancels too.
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_stale_before_reconnect")))
        runCurrent()
        assertEquals(1, bridge.pendingCancelCount())
        connection.currentHello.value = SocketHello(2, Hello())
        runCurrent()
        assertEquals(0, bridge.pendingCancelCount())
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_stale_before_reconnect")))
        runCurrent()
        assertTrue(
            "pending cancel cleared by reconnect must not affect new session",
            transport.resultsByCallId["dr_stale_before_reconnect"]!!.single().ok,
        )

        // close() is idempotent and prevents subsequent start().
        val registrationsBeforeClose = transport.registrations.size
        bridge.close()
        bridge.close()
        bridge.start()
        runCurrent()
        assertEquals(registrationsBeforeClose, transport.registrations.size)
        assertEquals(0, bridge.pendingCancelCount())
        assertEquals(0, bridge.inFlightCount())

        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun seededConcurrentSchedulingStateMachineMaintainsCancelInvariants() = runTest {
        val seeds = listOf(49106L, 20261229L, 1337L, 77777L, 99991L)
        val installations = listOf("a".repeat(32), "b".repeat(32))

        for (seed in seeds) {
            val rng = Random(seed)
            val dispatcher = StandardTestDispatcher(testScheduler)
            val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
            val transport = DualQueueTransport()
            val connection = FakeConnection()
            var clockNow = now
            val gatewayReadsByCall = mutableMapOf<String, Int>()
            val activeLatches = mutableMapOf<String, CompletableDeferred<Unit>>()
            val enteredCalls = mutableSetOf<String>()
            var currentTag = ""

            val gateway = FakeGateway().apply {
                recordHandler = { _, _, _, _, token ->
                    val tag = token ?: currentTag
                    gatewayReadsByCall[tag] = (gatewayReadsByCall[tag] ?: 0) + 1
                    enteredCalls += tag
                    activeLatches[tag]?.await()
                    HealthRecordBatch(emptyList(), null)
                }
            }
            val bridge = bridge(
                transport = transport,
                connection = connection,
                gateway = gateway,
                scope = bridgeScope,
                clock = { clockNow },
            )
            bridge.start()
            runCurrent()

            var seq = 0
            var sessionCounter = 1L
            // Track calls that had an unexpired, valid early cancel queued in the current session.
            val expectedEarlyCancelled = mutableSetOf<String>()
            val expectedNormalOk = mutableSetOf<String>()
            val expectedInFlightCancelled = mutableSetOf<String>()
            val allDeliveredCalls = mutableSetOf<String>()

            repeat(55) {
                assertTrue(
                    "seed=$seed pending cancel count exceeded cap",
                    bridge.pendingCancelCount() <= HealthReadBridge.MAX_PENDING_CANCELS,
                )
                val inst = installations[rng.nextInt(installations.size)]
                val foreignInst = installations.first { it != inst }
                when (rng.nextInt(7)) {
                    0 -> {
                        // Early cancel arrives on cancelQueue before callQueue delivers the call.
                        val id = "s${seed}_early_${seq++}"
                        transport.callGate.value = false
                        assertTrue(
                            transport.callQueue.trySend(
                                call(
                                    payload("records", types = listOf("steps")),
                                    id = id,
                                    origin = origin(
                                        installationId = inst,
                                        issuedAt = clockNow.minusSeconds(1),
                                        expiresAt = clockNow.plusSeconds(30),
                                    ),
                                ),
                            ).isSuccess,
                        )
                        assertTrue(
                            transport.cancelQueue.trySend(
                                cancelFrame(
                                    id = id,
                                    reason = if (rng.nextBoolean()) "timeout" else "caller_cancelled",
                                    origin = cancelOrigin(
                                        installationId = inst,
                                        issuedAt = clockNow,
                                        expiresAt = clockNow.plusSeconds(15),
                                    ),
                                ),
                            ).isSuccess,
                        )
                        runCurrent()
                        currentTag = id
                        transport.callGate.value = true
                        runCurrent()
                        expectedEarlyCancelled += id
                        allDeliveredCalls += id
                        assertEquals("seed=$seed early cancelled $id must never hit gateway", 0, gatewayReadsByCall[id] ?: 0)
                        assertEquals(
                            "seed=$seed early cancelled $id must return cancelled once",
                            listOf("cancelled"),
                            transport.resultsByCallId[id]?.map { it.code() },
                        )
                    }
                    1 -> {
                        // In-flight call starts, then receives a valid cancel through the cancel queue.
                        val id = "s${seed}_inflight_${seq++}"
                        val latch = CompletableDeferred<Unit>()
                        activeLatches[id] = latch
                        currentTag = id
                        assertTrue(
                            transport.callQueue.trySend(
                                call(
                                    payload("records", types = listOf("steps")),
                                    id = id,
                                    origin = origin(
                                        installationId = inst,
                                        issuedAt = clockNow.minusSeconds(1),
                                        expiresAt = clockNow.plusSeconds(30),
                                    ),
                                ),
                            ).isSuccess,
                        )
                        runCurrent()
                        assertTrue("seed=$seed $id should have entered gateway", id in enteredCalls)
                        assertTrue(
                            transport.cancelQueue.trySend(
                                cancelFrame(
                                    id = id,
                                    reason = "caller_cancelled",
                                    origin = cancelOrigin(
                                        installationId = inst,
                                        issuedAt = clockNow,
                                        expiresAt = clockNow.plusSeconds(15),
                                    ),
                                ),
                            ).isSuccess,
                        )
                        runCurrent()
                        expectedInFlightCancelled += id
                        allDeliveredCalls += id
                        assertEquals(
                            "seed=$seed in-flight cancelled $id must emit single cancelled result",
                            listOf("cancelled"),
                            transport.resultsByCallId[id]?.map { it.code() },
                        )
                        activeLatches.remove(id)
                    }
                    2 -> {
                        // Normal call preceded by an invalid or foreign-installation cancel must still succeed.
                        val id = "s${seed}_ok_${seq++}"
                        val badCancel = when (rng.nextInt(3)) {
                            0 -> cancelFrame(id = id, origin = null)
                            1 -> cancelFrame(
                                id = id,
                                origin = cancelOrigin(
                                    installationId = inst,
                                    issuedAt = clockNow.minusSeconds(20),
                                    expiresAt = clockNow.minusSeconds(1),
                                ),
                            )
                            else -> cancelFrame(
                                id = id,
                                origin = cancelOrigin(
                                    installationId = foreignInst,
                                    issuedAt = clockNow,
                                    expiresAt = clockNow.plusSeconds(15),
                                ),
                            )
                        }
                        assertTrue(transport.cancelQueue.trySend(badCancel).isSuccess)
                        runCurrent()
                        currentTag = id
                        assertTrue(
                            transport.callQueue.trySend(
                                call(
                                    payload("records", types = listOf("steps")),
                                    id = id,
                                    origin = origin(
                                        installationId = inst,
                                        issuedAt = clockNow.minusSeconds(1),
                                        expiresAt = clockNow.plusSeconds(30),
                                    ),
                                ),
                            ).isSuccess,
                        )
                        runCurrent()
                        expectedNormalOk += id
                        allDeliveredCalls += id
                        assertEquals("seed=$seed valid $id must hit gateway once", 1, gatewayReadsByCall[id] ?: 0)
                        assertEquals(1, transport.resultsByCallId[id]?.size)
                        assertTrue("seed=$seed valid $id must return ok", transport.resultsByCallId[id]!!.single().ok)
                    }
                    3 -> {
                        // Duplicate / delayed cancel for an already handled call must remain idempotent.
                        val existing = allDeliveredCalls.lastOrNull()
                        if (existing != null) {
                            val before = transport.resultsByCallId[existing]?.size ?: 0
                            assertTrue(
                                transport.cancelQueue.trySend(
                                    cancelFrame(
                                        id = existing,
                                        reason = "timeout",
                                        origin = cancelOrigin(
                                            installationId = inst,
                                            issuedAt = clockNow,
                                            expiresAt = clockNow.plusSeconds(15),
                                        ),
                                    ),
                                ).isSuccess,
                            )
                            runCurrent()
                            assertEquals(
                                "seed=$seed duplicate cancel for $existing must not emit another result",
                                before,
                                transport.resultsByCallId[existing]?.size ?: 0,
                            )
                        }
                    }
                    4 -> {
                        // Burst of orphan cancels to pressure bounded eviction.
                        repeat(12) {
                            val orphanId = "s${seed}_orphan_${seq++}"
                            assertTrue(
                                transport.cancelQueue.trySend(
                                    cancelFrame(
                                        id = orphanId,
                                        origin = cancelOrigin(
                                            installationId = inst,
                                            issuedAt = clockNow,
                                            expiresAt = clockNow.plusSeconds(15),
                                        ),
                                    ),
                                ).isSuccess,
                            )
                        }
                        runCurrent()
                        assertTrue(bridge.pendingCancelCount() <= HealthReadBridge.MAX_PENDING_CANCELS)
                    }
                    5 -> {
                        // Advance clock (sometimes past TTL to exercise expiry pruning).
                        clockNow = clockNow.plusSeconds(if (rng.nextBoolean()) 5L else 20L)
                        runCurrent()
                    }
                    6 -> {
                        // Session reset via reconnect or stop/start clears all pending cancels.
                        if (rng.nextBoolean()) {
                            connection.currentHello.value = SocketHello(++sessionCounter, Hello())
                        } else {
                            bridge.stop()
                            runCurrent()
                            assertEquals(0, bridge.pendingCancelCount())
                            assertEquals(0, bridge.inFlightCount())
                            bridge.start()
                        }
                        runCurrent()
                        assertEquals(0, bridge.pendingCancelCount())
                        assertEquals(0, bridge.inFlightCount())
                    }
                }
            }

            // Final global invariants for this seed.
            for (id in allDeliveredCalls) {
                assertEquals(
                    "seed=$seed every delivered call $id must produce exactly one result",
                    1,
                    transport.resultsByCallId[id]?.size,
                )
            }
            for (id in expectedEarlyCancelled) {
                assertEquals(0, gatewayReadsByCall[id] ?: 0)
            }
            for (id in expectedNormalOk) {
                assertEquals(1, gatewayReadsByCall[id] ?: 0)
            }
            assertTrue(expectedEarlyCancelled.isNotEmpty() || expectedNormalOk.isNotEmpty() || expectedInFlightCancelled.isNotEmpty())

            bridge.close()
            runCurrent()
            assertEquals(0, bridge.pendingCancelCount())
            assertEquals(0, bridge.inFlightCount())
            bridgeScope.cancel()
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun acceptedEarlyCancelSurvivesMoreThanMaxPendingOrphanCancels() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val connection = FakeConnection()
        val transport = DualQueueTransport(currentGeneration = { connection.currentHello.value?.generation })
        val gateway = FakeGateway()
        var clockNow = now
        val bridge = bridge(
            transport = transport,
            connection = connection,
            gateway = gateway,
            scope = bridgeScope,
            clock = { clockNow },
        )
        transport.callGate.value = false
        bridge.start()
        runCurrent()

        // Accepted call queued with a per-call slot; verified cancel stamps the slot directly,
        // then >64 orphan cancels flood the orphan ledger AND clock advances past cancel TTL.
        val _ = transport.enqueueCall(
            call(
                payload("records", types = listOf("steps")),
                id = "dr_accepted",
                origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(60)),
            ),
        )
        assertTrue(
            transport.enqueueCancel(
                cancelFrame(
                    id = "dr_accepted",
                    reason = "timeout",
                    origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(15)),
                ),
                now = clockNow,
            ),
        )
        runCurrent()

        for (i in 0 until HealthReadBridge.MAX_PENDING_CANCELS + 20) {
            assertTrue(
                transport.enqueueCancel(
                    cancelFrame(
                        id = "dr_flood_$i",
                        origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(15)),
                    ),
                    now = clockNow,
                ),
            )
        }
        runCurrent()
        assertEquals(HealthReadBridge.MAX_PENDING_CANCELS, bridge.pendingCancelCount())

        // Advance past the cancel origin TTL after ingress verification: accepted slot must stay cancelled.
        clockNow = clockNow.plusSeconds(31)
        transport.callGate.value = true
        runCurrent()

        assertEquals("verified cancel for an accepted call must never be evicted by orphan cancels or post-ingress expiry", 0, gateway.recordReads)
        assertEquals(listOf("cancelled"), transport.resultsByCallId["dr_accepted"]?.map { it.code() })

        // Verify cancel-channel overflow (no cancel frame delivered via cancelsFor) still cancels both early and active calls via slot.
        transport.simulateCancelQueueOverflow = true
        transport.callGate.value = false
        val _ = transport.enqueueCall(
            call(
                payload("records", types = listOf("steps")),
                id = "dr_overflow_early",
                origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(60)),
            ),
        )
        assertTrue(
            transport.enqueueCancel(
                cancelFrame(
                    id = "dr_overflow_early",
                    reason = "timeout",
                    origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(15)),
                ),
                now = clockNow,
            ),
        )
        transport.callGate.value = true
        runCurrent()
        assertEquals(0, gateway.recordReads)
        assertEquals(listOf("cancelled"), transport.resultsByCallId["dr_overflow_early"]?.map { it.code() })

        val enteredActive = CompletableDeferred<Unit>()
        val exitedActive = CompletableDeferred<Unit>()
        gateway.recordHandler = { _, _, _, _, _ ->
            enteredActive.complete(Unit)
            try {
                awaitCancellation()
            } finally {
                exitedActive.complete(Unit)
            }
        }
        val _ = transport.enqueueCall(
            call(
                payload("records", types = listOf("steps")),
                id = "dr_overflow_active",
                origin = origin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(60)),
            ),
        )
        runCurrent()
        assertTrue(enteredActive.isCompleted)
        assertTrue(
            transport.enqueueCancel(
                cancelFrame(
                    id = "dr_overflow_active",
                    reason = "caller_cancelled",
                    origin = cancelOrigin(issuedAt = clockNow, expiresAt = clockNow.plusSeconds(15)),
                ),
                now = clockNow,
            ),
        )
        runCurrent()
        assertTrue("slot cancel listener must release in-flight read even when cancel queue overflows", exitedActive.isCompleted)
        assertEquals(listOf("cancelled"), transport.resultsByCallId["dr_overflow_active"]?.map { it.code() })

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @Test fun staleSessionReadAfterReconnectDoesNotSendOnNewGenerationOrDeleteNewBinding() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val connection = FakeConnection()
        val transport = DualQueueTransport(currentGeneration = { connection.currentHello.value?.generation })
        val instA = "a".repeat(32)
        val instB = "b".repeat(32)
        val enteredGen1 = CompletableDeferred<Unit>()
        val releaseGen1 = CompletableDeferred<Unit>()
        val gen1Done = CompletableDeferred<Unit>()
        var gen1Reads = 0
        var gen2Reads = 0
        val gateway = FakeGateway().apply {
            recordHandler = { type, _, _, _, _ ->
                if (type == HealthReadType.STEPS) {
                    gen1Reads++
                    enteredGen1.complete(Unit)
                    // Simulate a non-cancellable native read returning after reconnect.
                    kotlinx.coroutines.withContext(kotlinx.coroutines.NonCancellable) {
                        releaseGen1.await()
                    }
                    gen1Done.complete(Unit)
                } else {
                    gen2Reads++
                }
                HealthRecordBatch(emptyList(), null)
            }
        }
        val bridge = bridge(transport = transport, connection = connection, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) {
            while (transport.registrationCount() < 1 || transport.activeCallCollectors.get() < 1) {
                kotlinx.coroutines.delay(5)
            }
        }
        val _ = transport.enqueueCall(
            call(
                payload("records", types = listOf("steps")),
                id = "dr_same",
                origin = origin(installationId = instA),
            ),
        )
        withTimeout(2_000) { enteredGen1.await() }

        // Reconnect to socket generation 2 while generation 1's read is still finishing.
        connection.currentHello.value = SocketHello(2L, Hello())
        // Release the stale generation 1 read: it must NOT emit a result onto generation 2.
        releaseGen1.complete(Unit)
        withTimeout(2_000) { gen1Done.await() }

        // Wait for generation 2 session to finish reset, register, and attach its call receiver,
        // then serve a new dr_same for instB.
        withTimeout(2_000) {
            while (transport.registrationCount() < 2 || transport.activeCallCollectors.get() < 1) {
                kotlinx.coroutines.delay(5)
            }
        }
        assertTrue(
            "stale generation 1 read must not emit any result after reconnect to generation 2",
            transport.resultsFor("dr_same").isEmpty(),
        )
        val _ = transport.enqueueCall(
            call(
                payload("records", types = listOf("distance")),
                id = "dr_same",
                origin = origin(installationId = instB),
            ),
        )
        withTimeout(2_000) {
            while (transport.resultsFor("dr_same").isEmpty()) kotlinx.coroutines.delay(5)
        }

        assertEquals(1, gen1Reads)
        assertEquals(1, gen2Reads)
        val results = transport.resultsFor("dr_same")
        assertEquals("only generation 2 result may be emitted", 1, results.size)
        assertTrue(results.single().ok)
        assertEquals(listOf<Long?>(2L), transport.resultGenerationsFor("dr_same"))

        bridge.close()
        scope.cancel()
    }

    @Test fun closeRacingBeforeStateForDoesNotResurrectInstallationState() = runBlocking {
        val enteredForeground = CompletableDeferred<Unit>()
        val allowContinue = CompletableDeferred<Unit>()
        val gateway = FakeGateway()
        val bridge = bridge(
            gateway = gateway,
            foreground = {
                enteredForeground.complete(Unit)
                runBlocking { allowContinue.await() }
                true
            },
        )
        val callJob = CoroutineScope(Dispatchers.Default).launch {
            val _ = runCatching { bridge.handleCall(call(payload(), id = "dr_resurrect")) }
        }
        withTimeout(2_000) { enteredForeground.await() }
        bridge.close()
        allowContinue.complete(Unit)
        withTimeout(2_000) { callJob.join() }

        assertNull(
            "closed bridge must never resurrect installation authorization state from a racing read",
            bridge.authorizationFor(origin().installationKey),
        )
        assertEquals(0, bridge.installationCount())
    }

    @Test fun stopAndRestartRacingWithInFlightReadDoesNotResurrectStateOrDiscardNewSessionCalls() = runBlocking {
        // Part A: old session read paused right before stateFor() must not resurrect state into restarted session.
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val connection = FakeConnection()
        val enteredForeground = CompletableDeferred<Unit>()
        val allowOldRead = CompletableDeferred<Unit>()
        val pauseOldRead = java.util.concurrent.atomic.AtomicBoolean(true)
        val gateway = FakeGateway()
        val bridge = bridge(
            transport = transport,
            connection = connection,
            gateway = gateway,
            scope = scope,
            foreground = {
                if (pauseOldRead.compareAndSet(true, false)) {
                    enteredForeground.complete(Unit)
                    runBlocking { allowOldRead.await() }
                }
                true
            },
        )
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }
        assertTrue(transport.calls.tryEmit(call(payload(), id = "dr_old_race")))
        withTimeout(2_000) { enteredForeground.await() }

        // Interleave stop() with a concurrent start() thread while stop()'s discardPending is executing.
        val enteredStopDiscard = CompletableDeferred<Unit>()
        val releaseStopDiscard = CompletableDeferred<Unit>()
        val stopDiscardArmed = java.util.concurrent.atomic.AtomicBoolean(true)
        val startReturned = java.util.concurrent.atomic.AtomicBoolean(false)
        transport.onDiscardPending = {
            if (stopDiscardArmed.compareAndSet(true, false)) {
                enteredStopDiscard.complete(Unit)
                runBlocking { releaseStopDiscard.await() }
                assertFalse(
                    "concurrent start() must not complete while stop() is still discarding shared transport queues",
                    startReturned.get(),
                )
            }
        }

        val stopJob = CoroutineScope(Dispatchers.Default).launch { bridge.stop() }
        withTimeout(2_000) { enteredStopDiscard.await() }
        val startJob = CoroutineScope(Dispatchers.Default).launch {
            bridge.start()
            startReturned.set(true)
        }
        // Give startJob a moment to hit the bridge lock while stop() holds it for discardPending.
        kotlinx.coroutines.delay(30)
        assertFalse("start() must wait until stop() finishes discardPending", startReturned.get())
        releaseStopDiscard.complete(Unit)
        withTimeout(2_000) {
            stopJob.join()
            startJob.join()
        }

        // Wait until the restarted session is open and subscribed BEFORE releasing the old read,
        // so a buggy stateFor() would deterministically resurrect state into the live new session.
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }
        allowOldRead.complete(Unit)
        kotlinx.coroutines.delay(50)
        assertNull(
            "old read racing with stop/start must not resurrect installation authorization state",
            bridge.authorizationFor(origin().installationKey),
        )
        assertEquals(0, bridge.installationCount())
        assertTrue(transport.resultsByCallId["dr_old_race"].isNullOrEmpty())

        // The restarted session must cleanly serve a new call without interference.
        val freshWaiter = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_fresh_after_stop"] = freshWaiter
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_fresh_after_stop")))
        assertTrue(withTimeout(2_000) { freshWaiter.await() }.ok)

        bridge.close()
        scope.cancel()
    }

    @Test fun resultSendAndBridgeStopOnSameSocketAreSerializedWithoutPostStopLeak() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        val transport = FakeTransport()
        val connection = FakeConnection()
        val gateway = FakeGateway()
        val bridge = bridge(transport = transport, connection = connection, gateway = gateway, scope = scope)
        bridge.start()
        withTimeout(2_000) { transport.calls.subscriptionCount.first { it > 0 } }

        val enteredResultSend = CompletableDeferred<Unit>()
        val allowResultSend = CompletableDeferred<Unit>()
        val resultArmed = java.util.concurrent.atomic.AtomicBoolean(true)
        transport.onResult = { callId ->
            if (callId == "dr_serial" && resultArmed.compareAndSet(true, false)) {
                enteredResultSend.complete(Unit)
                runBlocking { allowResultSend.await() }
            }
        }

        val waiter = CompletableDeferred<DeviceRelayResult>()
        transport.resultWaiters["dr_serial"] = waiter
        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_serial")))
        withTimeout(2_000) { enteredResultSend.await() }

        // Call stop() on the SAME WebSocket generation while sendResultOnce is actively calling transport.result().
        val stopFinished = java.util.concurrent.atomic.AtomicBoolean(false)
        val stopJob = CoroutineScope(Dispatchers.Default).launch {
            bridge.stop()
            stopFinished.set(true)
        }
        kotlinx.coroutines.delay(40)
        assertFalse(
            "bridge.stop() must not complete while an in-flight result send is still writing on the same socket",
            stopFinished.get(),
        )

        allowResultSend.complete(Unit)
        withTimeout(2_000) {
            assertTrue(waiter.await().ok)
            stopJob.join()
        }
        assertTrue(stopFinished.get())

        bridge.close()
        scope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun stopAndRestartOnRealChannelNeverOverlapsOldAndNewReceiversOrStealsCalls() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val connection = FakeConnection()
        val transport = DualQueueTransport(currentGeneration = { connection.currentHello.value?.generation })
        val gateway = FakeGateway()
        val oldReceiverExited = CompletableDeferred<Unit>()
        val allowOldReceiverExit = CompletableDeferred<Unit>()
        transport.onFirstCallCollectorExit = {
            oldReceiverExited.complete(Unit)
            allowOldReceiverExit.await()
        }
        val bridge = bridge(transport = transport, connection = connection, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()
        assertEquals(1, transport.registrations.size)
        assertEquals(1, transport.activeCallCollectors.get())

        // Stop session 1 (old receiver is still unwinding its Channel subscription) and immediately restart.
        bridge.stop()
        bridge.start()
        runCurrent()
        assertTrue("old receiver should be unwinding before new session opens", oldReceiverExited.isCompleted)
        assertEquals(
            "new session must not register or attach a second receiver while old receiver is still exiting",
            1,
            transport.registrations.size,
        )
        assertEquals(1, transport.maxConcurrentCallCollectors.get())

        // Once the old receiver finishes exiting, the new session registers and receives 100% of new calls.
        allowOldReceiverExit.complete(Unit)
        runCurrent()
        assertEquals(2, transport.registrations.size)
        assertEquals(1, transport.activeCallCollectors.get())
        assertEquals(1, transport.maxConcurrentCallCollectors.get())

        for (i in 1..5) {
            val _ = transport.enqueueCall(call(payload("records", types = listOf("steps")), id = "dr_after_restart_$i"))
        }
        runCurrent()
        for (i in 1..5) {
            val results = transport.resultsByCallId["dr_after_restart_$i"].orEmpty()
            assertEquals("call dr_after_restart_$i must be served by restarted session", 1, results.size)
            assertTrue(results.single().ok)
        }
        assertEquals(5, gateway.recordReads)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test fun invalidOrUnboundCancelFramesNeverCancelActiveRead() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val bridgeScope = CoroutineScope(SupervisorJob() + dispatcher)
        val transport = FakeTransport()
        val entered = CompletableDeferred<Unit>()
        val release = CompletableDeferred<Unit>()
        val gateway = FakeGateway().apply {
            recordHandler = { _, _, _, _, _ ->
                entered.complete(Unit)
                release.await()
                HealthRecordBatch(emptyList(), null)
            }
        }
        val bridge = bridge(transport = transport, gateway = gateway, scope = bridgeScope)
        bridge.start()
        runCurrent()

        assertTrue(transport.calls.tryEmit(call(payload("records", types = listOf("steps")), id = "dr_guard")))
        runCurrent()
        assertTrue(entered.isCompleted)

        // Unbound, expired, wrong-operation, wrong-device, and mismatched-generation cancels must be ignored.
        assertTrue(transport.cancels.tryEmit(cancelFrame(id = "dr_guard", origin = null)))
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(
                    id = "dr_guard",
                    origin = cancelOrigin(issuedAt = now.minusSeconds(30), expiresAt = now.minusSeconds(1)),
                ),
            ),
        )
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_guard", origin = origin(operation = "device.relay.call")),
            ),
        )
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_guard", origin = cancelOrigin(device = "dev_other")),
            ),
        )
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_guard", origin = cancelOrigin(generation = 43)),
            ),
        )
        assertTrue(
            transport.cancels.tryEmit(
                cancelFrame(id = "dr_guard", origin = cancelOrigin(installationId = "j".repeat(32))),
            ),
        )
        runCurrent()

        assertTrue("invalid cancels must not complete the active read", transport.resultsByCallId["dr_guard"].isNullOrEmpty())
        assertEquals("invalid cancels must not pollute pending cancel ledger", 0, bridge.pendingCancelCount())

        release.complete(Unit)
        runCurrent()
        val results = transport.resultsByCallId["dr_guard"].orEmpty()
        assertEquals(1, results.size)
        assertTrue("active read must complete normally after rejected cancels", results.single().ok)

        bridge.close()
        runCurrent()
        bridgeScope.cancel()
    }
}
