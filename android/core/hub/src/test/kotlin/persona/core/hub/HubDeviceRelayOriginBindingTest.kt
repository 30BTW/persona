package persona.core.hub

import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestCoroutineScheduler
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okio.ByteString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayDeviceID
import persona.core.contracts.api.DeviceRelayInstallationID
import persona.core.contracts.api.DeviceRelayManagerID
import persona.core.contracts.api.DeviceRelayOriginSupport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import java.net.InetAddress
import java.time.Instant

class HubDeviceRelayOriginBindingTest {
    private val now = Instant.parse("2026-12-23T00:00:00Z")
    private val installation = "i".repeat(32)

    private class FakeSocket(
        initialHello: SocketHello? = null,
        override val requiresSocketGeneration: Boolean = false,
    ) : HubConnection {
        val sent = mutableListOf<JsonObject>()
        val sentGenerations = mutableListOf<Long?>()
        @Volatile var onSend: (() -> Unit)? = null
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override val currentHello = MutableStateFlow<SocketHello?>(initialHello)
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean {
            onSend?.invoke()
            sent += message
            sentGenerations += currentHello.value?.generation
            return true
        }
    }

    private fun origin(
        channel: String = "health-read",
        operation: String = "device.relay.call",
        manager: String = "mgr-a",
        installationId: String = installation,
        generation: Long = 42L,
        device: String = "dev_phone",
        scope: String = "device.relay:$channel",
        issued: Instant = now.minusSeconds(5),
        expires: Instant = now.plusSeconds(30),
    ): JsonObject = buildJsonObject {
        put("version", 1)
        put("manager_id", manager)
        put("installation_id", installationId)
        put("installation_generation", generation)
        put("channel", channel)
        put("device_id", device)
        put("operation", operation)
        put("scope", scope)
        put("issued_at", issued.toString())
        put("expires_at", expires.toString())
    }

    private fun frame(
        type: String = "device_relay_call",
        channel: String = "health-read",
        callId: String = "dr_1",
        origin: JsonObject? = origin(
            channel = channel,
            operation = if (type == "device_relay_call") "device.relay.call" else "device.relay.cancel",
        ),
        payload: JsonObject? = null,
        reason: String? = null,
    ): JsonObject = buildJsonObject {
        put("type", type)
        put("channel", channel)
        put("call_id", callId)
        if (type == "device_relay_call") put("deadline_ms", 5_000)
        if (reason != null) put("reason", reason)
        if (origin != null) put("origin_binding", origin)
        if (payload != null) put("payload", payload)
    }

    private fun transport(
        socket: FakeSocket,
        managers: Set<String>? = null,
    ): HubDeviceRelayTransport = HubDeviceRelayTransport(
        connection = socket,
        expectedDeviceId = "dev_phone",
        clock = { now },
        activeManagerIds = { managers },
    ).also { it.requireOriginBinding("health-read") }

    private fun errorCode(socket: FakeSocket): String {
        val reply = socket.sent.last()
        assertEquals("device_relay_result", reply.getValue("type").jsonPrimitive.content)
        assertEquals(false, reply.getValue("ok").jsonPrimitive.content.toBooleanStrict())
        return reply.getValue("error").jsonObject.getValue("code").jsonPrimitive.content
    }

    @Test fun registrationAdvertisesRequiredVersionOneBinding() {
        val socket = FakeSocket()
        val transport = HubDeviceRelayTransport(socket, expectedDeviceId = "dev_phone")
        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration(
                    channel = "health-read",
                    deviceId = "dev_phone",
                    deviceName = "Phone",
                    originBinding = DeviceRelayOriginSupport(version = 1, required = true),
                ),
            ),
        )
        val wire = socket.sent.single()
        assertEquals("device_relay_register", wire.getValue("type").jsonPrimitive.content)
        assertEquals(1L, wire.getValue("protocol_version").jsonPrimitive.content.toLong())
        val binding = wire.getValue("origin_binding").jsonObject
        assertEquals(1L, binding.getValue("version").jsonPrimitive.content.toLong())
        assertTrue(binding.getValue("required").jsonPrimitive.content.toBooleanStrict())

        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration(
                    channel = "phone_control",
                    deviceId = "dev_phone",
                    deviceName = "Phone",
                ),
            ),
        )
        assertTrue("legacy channels omit origin_binding", "origin_binding" !in socket.sent.last())
    }

    @Test fun validCallPassesEveryVerifiedFieldAndIgnoresPayloadIdentity() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        val payload = buildJsonObject {
            put("protocol_version", 1)
            put("op", "capabilities")
            put("manager_id", "payload-spoof")
        }
        assertTrue(transport.accept(frame(payload = payload)))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(payload, call.payload)
        val origin = requireNotNull(call.origin)
        assertEquals("mgr-a", origin.managerId.raw)
        assertEquals(installation, origin.installationId.raw)
        assertEquals(42L, origin.installationGeneration)
        assertEquals("health-read", origin.channel)
        assertEquals("dev_phone", origin.deviceId.raw)
        assertEquals("device.relay.call", origin.operation)
        assertEquals("device.relay:health-read", origin.scope)
        assertEquals(now.minusSeconds(5), origin.issuedAt)
        assertEquals(now.plusSeconds(30), origin.expiresAt)
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun rfc3339NumericOffsetsAreAccepted() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        val offset = java.time.ZoneOffset.ofHours(8)
        val withOffset = origin()
            .with("issued_at", now.minusSeconds(5).atOffset(offset).toString())
            .with("expires_at", now.plusSeconds(30).atOffset(offset).toString())
        assertTrue(transport.accept(frame(origin = withOffset)))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(now.minusSeconds(5), call.origin?.issuedAt)
        assertEquals(now.plusSeconds(30), call.origin?.expiresAt)
        transport.close()
    }

    @Test fun missingOriginIsRequiredAndNeverReachesTheHandler() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame(origin = null)))
        assertEquals("origin_binding_required", errorCode(socket))
        val delivered = runCatching {
            withTimeout(50) { transport.callsFor("health-read").first() }
        }
        assertTrue("a rejected call must not be queued", delivered.exceptionOrNull() is kotlinx.coroutines.TimeoutCancellationException)
        transport.close()
    }

    @Test fun malformedClaimsAndTargetMismatchesAreInvalid() {
        val cases = listOf<(JsonObject) -> JsonObject>(
            { origin -> origin.with("version", 2) },
            { origin -> origin.without("manager_id") },
            { origin -> origin.with("manager_id", "") },
            { origin -> origin.with("installation_id", "short") },
            { origin -> origin.with("installation_generation", 0) },
            { origin -> origin.with("installation_generation", "42") },
            { origin -> origin.with("channel", "other") },
            { origin -> origin.with("operation", "device.relay.cancel") },
            { origin -> origin.with("scope", "device.relay:other") },
            { origin -> origin.with("device_id", "dev_other") },
            { origin -> origin.with("issued_at", "not-a-time") },
            { origin -> origin.with("issued_at", now.plusSeconds(40).toString()) },
            { origin -> origin.with("unexpected", "identity") },
        )
        for ((index, mutate) in cases.withIndex()) {
            val socket = FakeSocket()
            val transport = transport(socket)
            val raw = mutate(origin())
            assertTrue("case $index", transport.accept(frame(origin = raw)))
            assertEquals("case $index", "origin_binding_invalid", errorCode(socket))
            transport.close()
        }
    }

    @Test fun expiredBindingHasItsOwnCode() {
        val socket = FakeSocket()
        val transport = transport(socket)
        val expired = origin(issued = now.minusSeconds(60), expires = now.minusSeconds(1))
        assertTrue(transport.accept(frame(origin = expired)))
        assertEquals("origin_binding_expired", errorCode(socket))
    }

    @Test fun inactiveManagerIsRejected() {
        val socket = FakeSocket()
        val transport = transport(socket, managers = setOf("mgr-active"))
        assertTrue(transport.accept(frame()))
        assertEquals("origin_binding_invalid", errorCode(socket))
    }

    @Test fun validManagerIsAllowed() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket, managers = setOf("mgr-a"))
        assertTrue(transport.accept(frame()))
        assertEquals("dr_1", withTimeout(1_000) { transport.callsFor("health-read").first() }.callId)
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun cancelMustMatchTheActiveCallInstallationEpoch() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame()))
        val call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(42L, call.origin?.installationGeneration)

        val otherGeneration = origin(
            operation = "device.relay.cancel",
            generation = 43L,
        )
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherGeneration)))
        assertTrue("a rejected cancel must not send a call result", socket.sent.isEmpty())

        val otherInstallation = origin(
            operation = "device.relay.cancel",
            installationId = "j".repeat(32),
        )
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherInstallation)))
        assertTrue("a rejected cancel must not send a call result", socket.sent.isEmpty())

        val sameOwner = origin(operation = "device.relay.cancel")
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = sameOwner)))
        val cancel = withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertEquals("dr_1", cancel.callId)
        assertEquals(42L, cancel.origin?.installationGeneration)
        transport.result("health-read", "dr_1", persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { }))

        // Once the call finishes, an unknown cancel no longer inherits the old ownership.
        socket.sent.clear()
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = otherGeneration)))
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun hubTimeoutCancelWithoutOriginDoesNotBypassRequiredBinding() = runBlocking {
        val socket = FakeSocket()
        val transport = transport(socket)
        assertTrue(transport.accept(frame()))
        withTimeout(1_000) { transport.callsFor("health-read").first() }

        // An unbound timeout cancel must never bypass the protected channel's required origin binding.
        // The rejected cancel stays silent so it cannot complete the still-active call on the hub.
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = null, reason = "timeout")))
        assertTrue(socket.sent.isEmpty())
        val unboundDelivered = runCatching {
            withTimeout(50) { transport.cancelsFor("health-read").first() }
        }
        assertTrue(
            "unbound cancel must not be queued on a protected channel",
            unboundDelivered.exceptionOrNull() is kotlinx.coroutines.TimeoutCancellationException,
        )

        // The original owner's valid cancel still works, proving the rejected frame did not clear
        // the active call's ownership or emit a terminal result for it.
        assertTrue(transport.accept(frame(type = "device_relay_cancel", origin = origin(operation = "device.relay.cancel"))))
        withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun protectedAutomaticCancelWithFreshTtlIsAcceptedAfterOriginalCallOriginExpires() = runBlocking {
        val socket = FakeSocket()
        var current = now
        val transport = HubDeviceRelayTransport(
            connection = socket,
            expectedDeviceId = "dev_phone",
            clock = { current },
            activeManagerIds = { setOf("mgr-a") },
        ).also { it.requireOriginBinding("health-read") }

        val callOrigin = origin(
            operation = "device.relay.call",
            issued = current.minusSeconds(2),
            expires = current.plusSeconds(10),
        )
        assertTrue(transport.accept(frame(callId = "dr_auto_timeout", origin = callOrigin)))
        assertEquals("dr_auto_timeout", withTimeout(1_000) { transport.callsFor("health-read").first() }.callId)

        // Advance past the original call origin's TTL: the hub's automatic timeout cancel reissues
        // the same installation identity with operation=device.relay.cancel and a fresh 15s TTL.
        current = now.plusSeconds(20)
        val freshTimeoutOrigin = origin(
            operation = "device.relay.cancel",
            issued = current,
            expires = current.plusSeconds(15),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_auto_timeout",
                    reason = "timeout",
                    origin = freshTimeoutOrigin,
                ),
            ),
        )
        val deliveredTimeout = withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertEquals("dr_auto_timeout", deliveredTimeout.callId)
        assertEquals("timeout", deliveredTimeout.reason)
        assertEquals("device.relay.cancel", deliveredTimeout.origin?.operation)
        assertEquals(42L, deliveredTimeout.origin?.installationGeneration)
        assertEquals(current.plusSeconds(15), deliveredTimeout.origin?.expiresAt)
        assertTrue(socket.sent.isEmpty())

        // On a second call, verify unbound, expired, wrong-operation, and wrong-generation cancels
        // are all rejected before a fresh caller_cancelled binding from the same owner succeeds.
        val secondCallOrigin = origin(
            operation = "device.relay.call",
            issued = current,
            expires = current.plusSeconds(10),
        )
        assertTrue(transport.accept(frame(callId = "dr_auto_caller", origin = secondCallOrigin)))
        assertEquals("dr_auto_caller", withTimeout(1_000) { transport.callsFor("health-read").first() }.callId)

        assertTrue(transport.accept(frame(type = "device_relay_cancel", callId = "dr_auto_caller", reason = "caller_cancelled", origin = null)))
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_auto_caller",
                    reason = "caller_cancelled",
                    origin = origin(
                        operation = "device.relay.cancel",
                        issued = current.minusSeconds(30),
                        expires = current.minusSeconds(1),
                    ),
                ),
            ),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_auto_caller",
                    reason = "caller_cancelled",
                    origin = origin(
                        operation = "device.relay.call",
                        issued = current,
                        expires = current.plusSeconds(15),
                    ),
                ),
            ),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_auto_caller",
                    reason = "caller_cancelled",
                    origin = origin(
                        operation = "device.relay.cancel",
                        generation = 43L,
                        issued = current,
                        expires = current.plusSeconds(15),
                    ),
                ),
            ),
        )
        val rejected = runCatching { withTimeout(50) { transport.cancelsFor("health-read").first() } }
        assertTrue(
            "none of the invalid cancels may enter the cancel queue",
            rejected.exceptionOrNull() is kotlinx.coroutines.TimeoutCancellationException,
        )
        assertTrue(socket.sent.isEmpty())

        val freshCallerOrigin = origin(
            operation = "device.relay.cancel",
            issued = current,
            expires = current.plusSeconds(15),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_auto_caller",
                    reason = "caller_cancelled",
                    origin = freshCallerOrigin,
                ),
            ),
        )
        val deliveredCaller = withTimeout(1_000) { transport.cancelsFor("health-read").first() }
        assertEquals("dr_auto_caller", deliveredCaller.callId)
        assertEquals("caller_cancelled", deliveredCaller.reason)
        assertEquals("device.relay.cancel", deliveredCaller.origin?.operation)
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun optionalLegacyChannelStillAcceptsMissingOrigin() = runBlocking {
        val socket = FakeSocket()
        val transport = HubDeviceRelayTransport(socket, expectedDeviceId = "dev_phone", clock = { now })
        assertTrue(
            transport.register(
                DeviceRelayChannelRegistration("phone_control", deviceId = "dev_phone", deviceName = "Phone"),
            ),
        )
        assertTrue(transport.accept(frame(channel = "phone_control", origin = null)))
        val call = withTimeout(1_000) { transport.callsFor("phone_control").first() }
        assertNull(call.origin)
        assertTrue(socket.sent.size == 1) // registration only
        transport.close()
    }

    @Test fun acceptedCancelMarksCallSlotEvenWhenCancelChannelOverflowsAndClockAdvances() = runBlocking {
        val socket = FakeSocket(initialHello = SocketHello(1L, Hello()), requiresSocketGeneration = true)
        var current = now
        val transport = HubDeviceRelayTransport(
            connection = socket,
            expectedDeviceId = "dev_phone",
            clock = { current },
            activeManagerIds = { setOf("mgr-a") },
        ).also { it.requireOriginBinding("health-read") }

        assertTrue(
            transport.accept(
                frame(
                    callId = "dr_slot_1",
                    origin = origin(issued = current, expires = current.plusSeconds(10)),
                ),
            ),
        )
        val call1 = withTimeout(1_000) { transport.callsFor("health-read").first() }
        val slot1 = requireNotNull(call1.slot)
        assertEquals(1L, slot1.socketGeneration)
        assertTrue(!slot1.isCancelled)

        // Fill the independent cancel channel beyond its capacity (32) without consuming it.
        for (i in 0 until 40) {
            assertTrue(
                transport.accept(
                    frame(
                        type = "device_relay_cancel",
                        callId = "dr_fill_$i",
                        origin = origin(operation = "device.relay.cancel", issued = current, expires = current.plusSeconds(15)),
                    ),
                ),
            )
        }

        // Now accept a valid cancel for dr_slot_1: even though cancels channel is full, slot1 MUST be marked cancelled.
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_slot_1",
                    reason = "timeout",
                    origin = origin(operation = "device.relay.cancel", issued = current, expires = current.plusSeconds(15)),
                ),
            ),
        )
        assertTrue("accepted cancel must be recorded directly on call slot despite cancel-channel overflow", slot1.isCancelled)
        assertEquals("timeout", slot1.cancellationReason)

        // Advancing past the cancel origin TTL after ingress verification must NOT un-cancel an already-accepted slot.
        current = now.plusSeconds(30)
        assertTrue(slot1.isCancelled)

        // On a fresh call, invalid/expired/unbound/foreign cancels at ingress must still be rejected without marking the slot.
        assertTrue(
            transport.accept(
                frame(
                    callId = "dr_slot_2",
                    origin = origin(issued = current, expires = current.plusSeconds(15)),
                ),
            ),
        )
        val call2 = withTimeout(1_000) { transport.callsFor("health-read").first() }
        val slot2 = requireNotNull(call2.slot)
        assertTrue(transport.accept(frame(type = "device_relay_cancel", callId = "dr_slot_2", origin = null)))
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_slot_2",
                    origin = origin(operation = "device.relay.cancel", issued = current.minusSeconds(20), expires = current.minusSeconds(1)),
                ),
            ),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_slot_2",
                    origin = origin(operation = "device.relay.call", issued = current, expires = current.plusSeconds(15)),
                ),
            ),
        )
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_slot_2",
                    origin = origin(operation = "device.relay.cancel", installationId = "j".repeat(32), issued = current, expires = current.plusSeconds(15)),
                ),
            ),
        )
        assertTrue("rejected cancels must never mark the accepted call slot cancelled", !slot2.isCancelled)
        assertFalse("protected slot itself must refuse unbound cancellation", slot2.markCancelled("timeout", null))
        assertFalse(
            "protected slot itself must refuse mismatched installation origin",
            slot2.markCancelled(
                "timeout",
                persona.core.contracts.api.DeviceRelayOriginBinding(
                    version = 1,
                    managerId = DeviceRelayManagerID("mgr-a"),
                    installationId = DeviceRelayInstallationID("j".repeat(32)),
                    installationGeneration = 42L,
                    channel = "health-read",
                    deviceId = DeviceRelayDeviceID("dev_phone"),
                    operation = "device.relay.cancel",
                    scope = "device.relay:health-read",
                    issuedAt = current,
                    expiresAt = current.plusSeconds(15),
                ),
            ),
        )
        assertTrue(socket.sent.isEmpty())
        transport.close()
    }

    @Test fun staleGenerationResultDoesNotSendOnNewSocketOrDeleteNewCallBinding() = runBlocking {
        val socket = FakeSocket(initialHello = SocketHello(1L, Hello()), requiresSocketGeneration = true)
        val transport = transport(socket)
        val instA = "a".repeat(32)
        val instB = "b".repeat(32)

        // Generation 1 accepts dr_same for installation A and dr_only_gen1.
        assertTrue(transport.accept(frame(callId = "dr_same", origin = origin(installationId = instA))))
        assertTrue(transport.accept(frame(callId = "dr_only_gen1", origin = origin(installationId = instA))))
        val gen1Call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        val gen1OnlyCall = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals("dr_same", gen1Call.callId)
        assertEquals(1L, gen1Call.slot?.socketGeneration)

        // Reconnect to generation 2 and accept a new dr_same for installation B.
        socket.currentHello.value = SocketHello(2L, Hello())
        assertTrue(transport.accept(frame(callId = "dr_same", origin = origin(installationId = instB))))
        val gen2Call = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertEquals(instB, gen2Call.origin?.installationId?.raw)
        assertEquals(2L, gen2Call.slot?.socketGeneration)

        // Late results from generation 1 must NOT be sent on generation 2 and must NOT delete installation B's binding.
        val staleSameSent = transport.result(
            gen1Call,
            persona.core.contracts.api.DeviceRelayResult.error("cancelled", "stale gen1"),
        )
        val staleOnlySent = transport.result(
            gen1OnlyCall,
            persona.core.contracts.api.DeviceRelayResult.error("cancelled", "stale gen1 only"),
        )
        assertTrue("stale result from old generation must return false", !staleSameSent)
        assertTrue("stale result for non-colliding old call must also return false", !staleOnlySent)
        assertTrue("no stale result frame may be written onto the new socket", socket.sent.isEmpty())

        // Verify generation 2's binding for installation B is still intact: installation A cannot cancel dr_same.
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_same",
                    origin = origin(operation = "device.relay.cancel", installationId = instA),
                ),
            ),
        )
        assertTrue("foreign installation A must not cancel generation 2 slot", gen2Call.slot?.isCancelled == false)
        val spoofed = runCatching { withTimeout(50) { transport.cancelsFor("health-read").first() } }
        assertTrue(
            "generation 2 binding must remain intact and reject foreign installation cancel",
            spoofed.exceptionOrNull() is kotlinx.coroutines.TimeoutCancellationException,
        )

        // Generation 2's legitimate owner can cancel and send its own result cleanly.
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_same",
                    reason = "caller_cancelled",
                    origin = origin(operation = "device.relay.cancel", installationId = instB),
                ),
            ),
        )
        assertTrue("generation 2 owner cancel must mark gen2Call slot", gen2Call.slot?.isCancelled == true)
        assertTrue(
            transport.result(
                gen2Call,
                persona.core.contracts.api.DeviceRelayResult.error("cancelled", "gen2 cancelled"),
            ),
        )
        assertEquals(1, socket.sent.size)
        assertEquals(listOf<Long?>(2L), socket.sentGenerations)

        // Discard pending within the same generation also fences pre-discard calls from deleting post-discard bindings.
        assertTrue(transport.accept(frame(callId = "dr_epoch", origin = origin(installationId = instA))))
        val beforeDiscard = withTimeout(1_000) { transport.callsFor("health-read").first() }
        transport.discardPending("health-read")
        assertTrue(transport.accept(frame(callId = "dr_epoch", origin = origin(installationId = instB))))
        val afterDiscard = withTimeout(1_000) { transport.callsFor("health-read").first() }
        assertTrue(
            !transport.result(
                beforeDiscard,
                persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { }),
            ),
        )
        assertEquals(1, socket.sent.size)
        assertTrue(
            transport.result(
                afterDiscard,
                persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { }),
            ),
        )
        assertEquals(2, socket.sent.size)
        transport.close()
    }

    @Test fun resultSendAndChannelResetOnSameSocketAreSerializedWithoutPostResetLeak() = runBlocking {
        val socket = FakeSocket(initialHello = SocketHello(1L, Hello()), requiresSocketGeneration = true)
        val transport = transport(socket)
        val instA = "a".repeat(32)
        val instB = "b".repeat(32)

        assertTrue(transport.accept(frame(callId = "dr_same", origin = origin(installationId = instA))))
        val call1 = withTimeout(1_000) { transport.callsFor("health-read").first() }

        val enteredSend = kotlinx.coroutines.CompletableDeferred<Unit>()
        val allowSendFinish = kotlinx.coroutines.CompletableDeferred<Unit>()
        val sendArmed = java.util.concurrent.atomic.AtomicBoolean(true)
        socket.onSend = {
            if (sendArmed.compareAndSet(true, false)) {
                enteredSend.complete(Unit)
                runBlocking { allowSendFinish.await() }
            }
        }

        val sendResult = kotlinx.coroutines.CompletableDeferred<Boolean>()
        val sendThread = Thread {
            val ok = transport.result(
                call1,
                persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { put("step", 1) }),
            )
            sendResult.complete(ok)
        }.apply { start() }
        withTimeout(2_000) { enteredSend.await() }

        // Trigger channel reset (same WebSocket generation 1) while result() is between check and send.
        val resetFinished = java.util.concurrent.atomic.AtomicBoolean(false)
        val resetThread = Thread {
            transport.discardPending("health-read")
            resetFinished.set(true)
        }.apply { start() }

        delay(40)
        assertFalse(
            "same-socket channel reset must not complete while a prior-epoch result send is still in flight",
            resetFinished.get(),
        )

        allowSendFinish.complete(Unit)
        withTimeout(2_000) {
            assertTrue(sendResult.await())
        }
        sendThread.join(2_000)
        resetThread.join(2_000)
        assertTrue(resetFinished.get())
        assertEquals(1, socket.sent.size)

        // Reverse order on the SAME WebSocket generation 1: reset completes first, new call binds dr_same,
        // then old-epoch result must NOT send and must NOT clear new call's binding.
        socket.onSend = null
        assertTrue(transport.accept(frame(callId = "dr_same", origin = origin(installationId = instA))))
        val preResetCall = withTimeout(1_000) { transport.callsFor("health-read").first() }
        transport.discardPending("health-read")
        assertTrue(transport.accept(frame(callId = "dr_same", origin = origin(installationId = instB))))
        val postResetCall = withTimeout(1_000) { transport.callsFor("health-read").first() }

        assertFalse(
            transport.result(
                preResetCall,
                persona.core.contracts.api.DeviceRelayResult.error("cancelled", "stale epoch"),
            ),
        )
        assertEquals("stale pre-reset result must emit zero frames", 1, socket.sent.size)
        assertTrue(
            transport.accept(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_same",
                    origin = origin(operation = "device.relay.cancel", installationId = instA),
                ),
            ),
        )
        assertFalse("post-reset binding for instB must stay intact", postResetCall.slot?.isCancelled == true)
        assertTrue(
            transport.result(
                postResetCall,
                persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { put("step", 2) }),
            ),
        )
        assertEquals(2, socket.sent.size)
        transport.close()
    }

    @Test fun rejectedCallSendErrorAndChannelResetOnSameSocketAreSerialized() = runBlocking {
        val socket = FakeSocket(initialHello = SocketHello(1L, Hello()), requiresSocketGeneration = true)
        val transport = transport(socket)

        val enteredSend = kotlinx.coroutines.CompletableDeferred<Unit>()
        val allowSendFinish = kotlinx.coroutines.CompletableDeferred<Unit>()
        val sendArmed = java.util.concurrent.atomic.AtomicBoolean(true)
        socket.onSend = {
            if (sendArmed.compareAndSet(true, false)) {
                enteredSend.complete(Unit)
                runBlocking { allowSendFinish.await() }
            }
        }

        // Trigger an OriginBinding rejection (missing origin) that calls sendError().
        val rejectThread = Thread {
            assertTrue(transport.accept(frame(callId = "dr_reject_race", origin = null)))
        }.apply { start() }
        withTimeout(2_000) { enteredSend.await() }

        // Trigger channel reset on the SAME WebSocket generation 1 while sendError() is in flight.
        val resetFinished = java.util.concurrent.atomic.AtomicBoolean(false)
        val resetThread = Thread {
            transport.discardPending("health-read")
            resetFinished.set(true)
        }.apply { start() }

        delay(40)
        assertFalse(
            "same-socket channel reset must not complete while a rejection sendError() is still in flight",
            resetFinished.get(),
        )

        allowSendFinish.complete(Unit)
        rejectThread.join(2_000)
        resetThread.join(2_000)
        assertTrue(resetFinished.get())
        assertEquals("origin_binding_required", errorCode(socket))
        transport.close()
    }

    @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
    @Test fun okHttpHubConnectionSendOnGenerationAndRetirementAreSerialized() = runBlocking {
        class BarrierWebSocket(private val req: Request, private val listener: WebSocketListener) : WebSocket {
            val sent = mutableListOf<JsonObject>()
            val cancelled = java.util.concurrent.atomic.AtomicBoolean(false)
            @Volatile var onSend: (() -> Unit)? = null
            fun receive(text: String) = listener.onMessage(this, text)
            override fun request() = req
            override fun queueSize() = 0L
            override fun send(text: String): Boolean {
                onSend?.invoke()
                sent += JsonCodec.parseToJsonElement(text).jsonObject
                return true
            }
            override fun send(bytes: ByteString) = true
            override fun close(code: Int, reason: String?) = true
            override fun cancel() {
                cancelled.set(true)
            }
        }

        val scheduler = TestCoroutineScheduler()
        val sockets = mutableListOf<BarrierWebSocket>()
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest) =
                    MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
            }
            start(InetAddress.getLoopbackAddress(), 0)
        }
        val connection = OkHttpHubConnection(
            HubConnectionConfig(
                "test-hub",
                null,
                "test-token",
                listOf(Endpoint(server.url("/").toString(), "lan")),
                "test",
                deviceId = "dev_phone",
                build = JsonPrimitive(7),
                os = buildJsonObject {
                    put("name", "Android")
                    put("version", "test")
                    put("sdk", 36)
                },
            ),
            HubNetwork("test-network", transport = HubNetworkTransport.Wifi),
            dispatcher = StandardTestDispatcher(scheduler),
            clockMillis = { scheduler.currentTime },
            webSocketFactory = object : WebSocket.Factory {
                override fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket {
                    val ws = BarrierWebSocket(request, listener)
                    sockets += ws
                    listener.onOpen(
                        ws,
                        Response.Builder().request(request).protocol(Protocol.HTTP_1_1)
                            .code(101).message("Switching Protocols").build(),
                    )
                    ws.receive("""{"type":"hello","hub_id":"test-hub","features":[]}""")
                    return ws
                }
            },
        )
        try {
            withTimeout(5_000) {
                while (connection.currentHello.value?.generation != 1L) {
                    scheduler.runCurrent()
                    delay(10)
                }
            }
            val ws1 = sockets.last()
            val enteredSend = kotlinx.coroutines.CompletableDeferred<Unit>()
            val allowSendFinish = kotlinx.coroutines.CompletableDeferred<Unit>()
            val armed = java.util.concurrent.atomic.AtomicBoolean(true)
            ws1.onSend = {
                if (armed.compareAndSet(true, false)) {
                    enteredSend.complete(Unit)
                    runBlocking { allowSendFinish.await() }
                }
            }

            val sendResult = kotlinx.coroutines.CompletableDeferred<Boolean>()
            val sendThread = Thread {
                val ok = connection.sendOnGeneration(
                    1L,
                    buildJsonObject {
                        put("type", "device_relay_result")
                        put("call_id", "dr_barrier")
                    },
                )
                sendResult.complete(ok)
            }.apply { start() }
            withTimeout(2_000) { enteredSend.await() }

            // Retire ws1 via reconnect() while sendOnGeneration(1L) is actively enqueuing onto ws1.
            val retireThread = Thread { connection.reconnect() }.apply { start() }
            delay(40)
            assertFalse(
                "socket retirement/cancel must not proceed while sendOnGeneration is still enqueuing on that socket",
                ws1.cancelled.get(),
            )

            allowSendFinish.complete(Unit)
            withTimeout(2_000) { assertTrue(sendResult.await()) }
            sendThread.join(2_000)
            retireThread.join(2_000)
            assertTrue(ws1.cancelled.get())
            assertFalse(
                "after retirement, sendOnGeneration(1L) must be rejected",
                connection.sendOnGeneration(1L, buildJsonObject { put("type", "device_relay_result") }),
            )
        } finally {
            connection.close()
            scheduler.runCurrent()
            server.close()
        }
    }

    @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
    @Test fun okHttpHubConnectionSendOnGenerationFencesStaleRelayResultsAcrossReconnect() = runBlocking {
        class RecordingWebSocket(private val req: Request, private val listener: WebSocketListener) : WebSocket {
            val sent = mutableListOf<JsonObject>()
            fun receive(text: String) = listener.onMessage(this, text)
            override fun request() = req
            override fun queueSize() = 0L
            override fun send(text: String): Boolean {
                sent += JsonCodec.parseToJsonElement(text).jsonObject
                return true
            }
            override fun send(bytes: ByteString) = true
            override fun close(code: Int, reason: String?) = true
            override fun cancel() = Unit
        }

        val scheduler = TestCoroutineScheduler()
        val sockets = mutableListOf<RecordingWebSocket>()
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest) =
                    MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
            }
            start(InetAddress.getLoopbackAddress(), 0)
        }
        val connection = OkHttpHubConnection(
            HubConnectionConfig(
                "test-hub",
                null,
                "test-token",
                listOf(Endpoint(server.url("/").toString(), "lan")),
                "test",
                deviceId = "dev_phone",
                build = JsonPrimitive(7),
                os = buildJsonObject {
                    put("name", "Android")
                    put("version", "test")
                    put("sdk", 36)
                },
            ),
            HubNetwork("test-network", transport = HubNetworkTransport.Wifi),
            dispatcher = StandardTestDispatcher(scheduler),
            clockMillis = { scheduler.currentTime },
            webSocketFactory = object : WebSocket.Factory {
                override fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket {
                    val ws = RecordingWebSocket(request, listener)
                    sockets += ws
                    listener.onOpen(
                        ws,
                        Response.Builder().request(request).protocol(Protocol.HTTP_1_1)
                            .code(101).message("Switching Protocols").build(),
                    )
                    ws.receive("""{"type":"hello","hub_id":"test-hub","features":[]}""")
                    return ws
                }
            },
        )
        val transport = HubDeviceRelayTransport(
            connection = connection,
            expectedDeviceId = "dev_phone",
            clock = { now },
        ).also { it.requireOriginBinding("health-read") }
        connection.phoneMessageHandler = { raw -> transport.accept(raw) }

        try {
            withTimeout(5_000) {
                while (connection.currentHello.value?.generation != 1L) {
                    scheduler.runCurrent()
                    delay(10)
                }
            }
            val ws1 = sockets.last()
            val instA = "a".repeat(32)
            val instB = "b".repeat(32)

            ws1.receive(frame(callId = "dr_same", origin = origin(installationId = instA)).toString())
            scheduler.runCurrent()
            val gen1Call = withTimeout(1_000) { transport.callsFor("health-read").first() }
            assertEquals(1L, gen1Call.slot?.socketGeneration)

            // Reconnect to socket generation 2 and accept a new dr_same for installation B.
            connection.reconnect()
            withTimeout(5_000) {
                while (connection.currentHello.value?.generation != 2L) {
                    scheduler.runCurrent()
                    delay(10)
                }
            }
            val ws2 = sockets.last()
            ws2.receive(frame(callId = "dr_same", origin = origin(installationId = instB)).toString())
            scheduler.runCurrent()
            val gen2Call = withTimeout(1_000) { transport.callsFor("health-read").first() }
            assertEquals(2L, gen2Call.slot?.socketGeneration)

            // Stale generation-1 sendOnGeneration and transport.result must NEVER write to ws2 or clear instB's binding.
            assertFalse(connection.sendOnGeneration(null, buildJsonObject { put("type", "device_relay_result") }))
            assertFalse(connection.sendOnGeneration(1L, buildJsonObject { put("type", "device_relay_result") }))
            assertFalse(
                transport.result(
                    gen1Call,
                    persona.core.contracts.api.DeviceRelayResult.error("cancelled", "stale gen1"),
                ),
            )
            assertTrue("ws2 must receive zero frames from stale generation 1", ws2.sent.none { it["type"]?.jsonPrimitive?.content == "device_relay_result" })

            // Generation-2 foreign cancel from instA is still rejected; legitimate gen2Call result lands on ws2.
            ws2.receive(
                frame(
                    type = "device_relay_cancel",
                    callId = "dr_same",
                    origin = origin(operation = "device.relay.cancel", installationId = instA),
                ).toString(),
            )
            scheduler.runCurrent()
            assertFalse(gen2Call.slot?.isCancelled == true)

            assertTrue(
                transport.result(
                    gen2Call,
                    persona.core.contracts.api.DeviceRelayResult.ok(buildJsonObject { put("ok", true) }),
                ),
            )
            val delivered = ws2.sent.filter { it["type"]?.jsonPrimitive?.content == "device_relay_result" }
            assertEquals(1, delivered.size)
            assertEquals("dr_same", delivered.single().getValue("call_id").jsonPrimitive.content)
        } finally {
            transport.close()
            connection.close()
            scheduler.runCurrent()
            server.close()
        }
    }

    private fun JsonObject.with(key: String, value: Any?): JsonObject = buildJsonObject {
        for ((k, v) in this@with) if (k != key) put(k, v)
        when (value) {
            null -> Unit
            is Int -> put(key, value)
            is Long -> put(key, value)
            is String -> put(key, value)
            else -> error("unsupported test value")
        }
    }

    private fun JsonObject.without(key: String): JsonObject = buildJsonObject {
        for ((k, v) in this@without) if (k != key) put(k, v)
    }
}
