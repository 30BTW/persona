package persona.platform.phonetools

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayOriginBinding
import persona.core.contracts.api.DeviceRelayOriginSupport
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import java.time.Duration
import java.time.Instant
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Foreground-only, read-only Health bridge on the protected `health-read` relay channel.
 *
 * Every cursor and authorization snapshot is held under the origin's manager/installation/generation key. A new
 * installation epoch starts with empty state, and disconnect/logout cancels reads and drops every cursor. Health
 * Connect failures stay explicit: no unavailable, revoked, offline or background state is ever returned as an empty
 * successful page.
 */
class HealthReadBridge internal constructor(
    private val transport: DeviceRelayTransport,
    private val connection: HubConnection,
    private val deviceId: String,
    private val deviceName: String,
    private val appVersion: String,
    private val gateway: HealthReadGateway,
    private val scope: CoroutineScope,
    private val foreground: () -> Boolean,
    private val online: () -> Boolean,
    private val now: () -> Instant,
) : AutoCloseable {
    private class InstallationState {
        var permission: String = "unknown"
        var availability: String = "unknown"
        var lastSnapshot: Instant = Instant.EPOCH
        val cursors = LinkedHashMap<String, CursorEntry>()
        // Cursor pages and permission snapshots for one installation advance in request order.
        val mutex = Mutex()
    }

    private class CursorEntry(
        val op: HealthReadOp,
        val types: List<HealthReadType>,
        val window: HealthWindow,
        val state: CursorState,
    )

    private sealed interface CursorState
    private class SummaryCursor(val items: List<JsonObject>, var offset: Int) : CursorState
    private class WorkoutCursor(var pageToken: String?) : CursorState
    private class RecordTypeState(var token: String? = null, var initialized: Boolean = false)
    private class RecordCursor(
        val types: List<HealthReadType>,
        val typeStates: MutableMap<HealthReadType, RecordTypeState> = mutableMapOf(),
        val pending: MutableList<HealthRecordItem> = mutableListOf(),
        var initialized: Boolean = false,
    ) : CursorState
    private class ChangeTypeState(var token: String, var lastHasMore: Boolean = false)
    private class ChangeCursor(
        val types: List<HealthReadType>,
        val typeStates: MutableMap<HealthReadType, ChangeTypeState> = mutableMapOf(),
        val pending: MutableList<HealthChangeItem> = mutableListOf(),
        var baseline: Boolean = true,
    ) : CursorState

    private class InFlightCall(
        val job: Job,
        val installationKey: DeviceRelayOriginBinding.InstallationKey?,
        val sendCancelledOnce: () -> Unit,
    )

    private data class PendingCancelKey(
        val callId: String,
        val installationKey: DeviceRelayOriginBinding.InstallationKey,
    )

    private class PendingCancel(
        val reason: String,
        val expiresAt: Instant,
    )

    private enum class DispatchOutcome {
        SESSION_CLOSED,
        DUPLICATE_IN_FLIGHT,
        EARLY_CANCELLED,
        REGISTERED,
    }

    private class SessionState(
        val generation: Long,
        val socketGeneration: Long?,
    ) {
        val installations = LinkedHashMap<DeviceRelayOriginBinding.InstallationKey, InstallationState>()
        val inFlight = HashMap<String, InFlightCall>()
        val pendingCancels = LinkedHashMap<PendingCancelKey, PendingCancel>()
        var active: Boolean = true
    }

    private val lock = Any()
    private var activeSession: SessionState? = null
    private var directSession: SessionState? = null
    private var sessionGeneration: Long = 0L
    private var serveJob: Job? = null
    private val activeReceivers = mutableListOf<Job>()
    private val retiringReceivers = mutableListOf<Job>()
    @Volatile private var closed = false

    fun start() {
        val jobToStart = synchronized(lock) {
            if (closed || serveJob != null) return
            scope.launch(start = CoroutineStart.LAZY) {
                serveLoop()
            }.also { serveJob = it }
        }
        jobToStart.start()
    }

    fun stop() {
        val (jobToCancel, receiversToCancel, entries) = synchronized(lock) {
            val serve = serveJob.also { serveJob = null }
            val receivers = retireActiveReceiversLocked()
            val old = activeSession.also { activeSession = null }
            old?.active = false
            directSession?.active = false
            directSession = null
            sessionGeneration++
            val active = old?.let { session ->
                session.pendingCancels.clear()
                session.installations.clear()
                session.inFlight.values.toList().also { session.inFlight.clear() }
            }.orEmpty()
            // Discard shared transport queues inside lock so a concurrent start() cannot open a new
            // session and race with stale teardown cleanup.
            transport.discardPending(CHANNEL)
            Triple(serve, receivers, active)
        }
        jobToCancel?.cancel(CancellationException("health bridge stopped"))
        receiversToCancel.forEach { it.cancel(CancellationException("health bridge stopped")) }
        entries.forEach { it.job.cancel(CancellationException("health bridge stopped")) }
    }

    private suspend fun serveLoop() {
        val ownerJob = checkNotNull(currentCoroutineContext()[Job])
        connection.currentHello.collectLatest { hello ->
            // Wait for any stopped or disconnected prior receivers to completely detach from the
            // shared Channel before resetting, registering, or subscribing a new session.
            val (toCancel, toJoin) = synchronized(lock) {
                if (closed || serveJob !== ownerJob) return@collectLatest
                val newlyRetired = retireActiveReceiversLocked()
                newlyRetired to retiringReceivers.filter { !it.isCompleted }
            }
            toCancel.forEach { it.cancel(CancellationException("disconnected")) }
            for (receiver in toJoin) {
                receiver.join()
            }
            val session = resetForSession(ownerJob, socketGeneration = hello?.generation) ?: return@collectLatest
            if (!isSessionActive(ownerJob, session)) return@collectLatest
            transport.requireOriginBinding(CHANNEL)
            register()
            try {
                kotlinx.coroutines.coroutineScope {
                    val callJobsScope = this
                    val cancelReceiver = launch(start = CoroutineStart.LAZY) {
                        transport.cancelsFor(CHANNEL).collect { cancel -> cancel(cancel, session) }
                    }
                    val callReceiver = launch(start = CoroutineStart.LAZY) {
                        transport.callsFor(CHANNEL).collect { call ->
                            dispatchCall(callJobsScope, call, session)
                        }
                    }
                    if (!registerReceivers(ownerJob, session, cancelReceiver, callReceiver)) {
                        cancelReceiver.cancel(CancellationException("session closed"))
                        callReceiver.cancel(CancellationException("session closed"))
                        return@coroutineScope
                    }
                    cancelReceiver.start()
                    callReceiver.start()
                }
            } finally {
                cancelAllInFlight(session)
            }
        }
    }

    private fun registerReceivers(
        ownerJob: Job,
        session: SessionState,
        cancelReceiver: Job,
        callReceiver: Job,
    ): Boolean {
        val receivers = listOf(cancelReceiver, callReceiver)
        val registered = synchronized(lock) {
            if (closed || serveJob !== ownerJob || !session.active || activeSession !== session) {
                false
            } else {
                activeReceivers.addAll(receivers)
                true
            }
        }
        if (!registered) return false
        for (receiver in receivers) {
            receiver.invokeOnCompletion {
                synchronized(lock) {
                    activeReceivers.remove(receiver)
                    retiringReceivers.remove(receiver)
                }
            }
        }
        return true
    }

    private fun retireActiveReceiversLocked(): List<Job> {
        if (activeReceivers.isEmpty()) return emptyList()
        val moved = activeReceivers.toList()
        activeReceivers.clear()
        for (receiver in moved) {
            if (!receiver.isCompleted && receiver !in retiringReceivers) {
                retiringReceivers += receiver
            }
        }
        return moved
    }

    private fun isSessionActive(ownerJob: Job, session: SessionState): Boolean = synchronized(lock) {
        !closed && serveJob === ownerJob && session.active && activeSession === session
    }

    private fun dispatchCall(callScope: CoroutineScope, call: DeviceRelayCall, session: SessionState) {
        val callId = call.callId.trim()
        if (callId.isEmpty()) return

        val resultSent = AtomicBoolean(false)
        lateinit var entry: InFlightCall

        fun removeInFlight() {
            synchronized(lock) {
                if (session.inFlight[callId] === entry) {
                    session.inFlight.remove(callId)
                }
            }
        }

        fun sendResultOnce(result: DeviceRelayResult) {
            synchronized(lock) {
                if (closed || !session.active || activeSession !== session) return
                val expectedSocketGen = session.socketGeneration
                if (expectedSocketGen != null && connection.currentHello.value?.generation != expectedSocketGen) {
                    return
                }
                if (!resultSent.compareAndSet(false, true)) return
                if (session.inFlight[callId] === entry) {
                    session.inFlight.remove(callId)
                }
                // Serialize non-blocking result emission with stop()/close()/resetForSession()
                // (lock order: HealthReadBridge.lock -> HubDeviceRelayTransport.lock -> OkHttpHubConnection.lock).
                val _ = transport.result(call, result)
                call.slot?.markFinished()
            }
        }

        val job = callScope.launch(start = CoroutineStart.LAZY) {
            val result = try {
                withTimeout(call.deadlineMs) { handleCallInternal(call, session) }
            } catch (_: TimeoutCancellationException) {
                DeviceRelayResult.error("unavailable", "Health read timed out")
            } catch (cancelled: CancellationException) {
                sendResultOnce(DeviceRelayResult.error("cancelled", "Health read cancelled"))
                throw cancelled
            }
            sendResultOnce(result)
        }

        val callOrigin = call.origin?.takeIf {
            call.channel == CHANNEL && hasValidOriginClaims(it, CALL_OPERATION)
        }
        entry = InFlightCall(
            job = job,
            installationKey = callOrigin?.installationKey,
            sendCancelledOnce = {
                sendResultOnce(DeviceRelayResult.error("cancelled", "Health read cancelled"))
            },
        )

        var earlyCancelReason: String? = null
        val outcome = synchronized(lock) {
            val currentTime = now()
            prunePendingCancelsLocked(session, currentTime)
            if (closed || !session.active || activeSession !== session) {
                DispatchOutcome.SESSION_CLOSED
            } else {
                val pending = callOrigin?.let {
                    session.pendingCancels.remove(PendingCancelKey(callId, it.installationKey))
                }
                val slotCancelReason = callOrigin?.let { call.slot?.cancelledReasonFor(it.installationKey) }
                val existing = session.inFlight[callId]
                if (slotCancelReason != null || pending != null) {
                    earlyCancelReason = slotCancelReason ?: pending?.reason
                    DispatchOutcome.EARLY_CANCELLED
                } else if (existing != null && !existing.job.isCompleted && !existing.job.isCancelled) {
                    DispatchOutcome.DUPLICATE_IN_FLIGHT
                } else {
                    session.inFlight[callId] = entry
                    DispatchOutcome.REGISTERED
                }
            }
        }

        when (outcome) {
            DispatchOutcome.SESSION_CLOSED, DispatchOutcome.DUPLICATE_IN_FLIGHT -> {
                job.cancel(CancellationException("dropped"))
                return
            }
            DispatchOutcome.EARLY_CANCELLED -> {
                job.cancel(CancellationException(earlyCancelReason ?: "caller_cancelled"))
                sendResultOnce(DeviceRelayResult.error("cancelled", "Health read cancelled"))
                return
            }
            DispatchOutcome.REGISTERED -> {
                job.invokeOnCompletion { cause ->
                    removeInFlight()
                    if (cause is CancellationException) {
                        entry.sendCancelledOnce()
                    }
                    call.slot?.markFinished()
                }
                val racedCancelReason = call.slot?.attachCancelListener(callOrigin?.installationKey) { reason ->
                    job.cancel(CancellationException(reason))
                }
                if (racedCancelReason != null) {
                    job.cancel(CancellationException(racedCancelReason))
                    return
                }
                job.start()
            }
        }
    }

    private fun register() {
        val registration = DeviceRelayChannelRegistration(
            channel = CHANNEL,
            protocolVersion = 1,
            deviceId = deviceId,
            deviceName = deviceName,
            platform = "android",
            appVersion = appVersion,
            meta = buildJsonObject {
                put("read_only", true)
                put("foreground_only", true)
                put("protocol_versions", buildJsonArray { add(JsonPrimitive(1)) })
            },
            originBinding = DeviceRelayOriginSupport(version = 1, required = true),
        )
        transport.register(registration)
    }

    private fun cancel(cancel: DeviceRelayCancel, session: SessionState) {
        if (cancel.channel != CHANNEL) return
        val callId = cancel.callId.trim()
        if (callId.isEmpty()) return
        val origin = cancel.origin ?: return
        val currentTime = now()
        if (validateOrigin(origin, CANCEL_OPERATION, currentTime) != null) return
        val reason = cancel.reason.trim().ifEmpty { "caller_cancelled" }

        val activeToCancel: InFlightCall? = synchronized(lock) {
            prunePendingCancelsLocked(session, currentTime)
            if (closed || !session.active || activeSession !== session) return
            val active = session.inFlight[callId]
            if (active != null) {
                if (active.installationKey != origin.installationKey) {
                    return
                }
                active
            } else {
                recordPendingCancelLocked(
                    session = session,
                    key = PendingCancelKey(callId, origin.installationKey),
                    reason = reason,
                    originExpiresAt = origin.expiresAt,
                    currentTime = currentTime,
                )
                null
            }
        }
        activeToCancel?.job?.cancel(CancellationException(reason))
    }

    private fun recordPendingCancelLocked(
        session: SessionState,
        key: PendingCancelKey,
        reason: String,
        originExpiresAt: Instant,
        currentTime: Instant,
    ) {
        val maxExpiry = currentTime.plus(PENDING_CANCEL_TTL)
        val expiresAt = if (originExpiresAt.isBefore(maxExpiry)) originExpiresAt else maxExpiry
        session.pendingCancels.remove(key)
        session.pendingCancels[key] = PendingCancel(reason = reason, expiresAt = expiresAt)
        while (session.pendingCancels.size > MAX_PENDING_CANCELS) {
            val eldest = session.pendingCancels.keys.firstOrNull() ?: break
            session.pendingCancels.remove(eldest)
        }
    }

    private fun prunePendingCancelsLocked(session: SessionState, currentTime: Instant) {
        val iterator = session.pendingCancels.entries.iterator()
        while (iterator.hasNext()) {
            if (!iterator.next().value.expiresAt.isAfter(currentTime)) {
                iterator.remove()
            }
        }
    }

    internal fun cancelCall(callId: String, reason: String = "caller_cancelled") {
        val active = synchronized(lock) { activeSession?.inFlight?.get(callId.trim()) }
        active?.job?.cancel(CancellationException(reason.trim().ifEmpty { "caller_cancelled" }))
    }

    private fun cancelAllInFlight(session: SessionState) {
        val entries = synchronized(lock) {
            if (activeSession !== session) return
            session.active = false
            activeSession = null
            session.pendingCancels.clear()
            session.installations.clear()
            session.inFlight.values.toList().also { session.inFlight.clear() }
        }
        entries.forEach { it.job.cancel(CancellationException("disconnected")) }
    }

    private fun resetForSession(ownerJob: Job, socketGeneration: Long?): SessionState? {
        val (entries, nextSession) = synchronized(lock) {
            if (closed || serveJob !== ownerJob) return null
            val old = activeSession.also { activeSession = null }
            old?.active = false
            directSession?.active = false
            directSession = null
            val active = old?.let { session ->
                session.pendingCancels.clear()
                session.installations.clear()
                session.inFlight.values.toList().also { session.inFlight.clear() }
            }.orEmpty()
            transport.discardPending(CHANNEL)
            val created = if (socketGeneration != null) {
                SessionState(++sessionGeneration, socketGeneration).also { activeSession = it }
            } else {
                sessionGeneration++
                null
            }
            active to created
        }
        entries.forEach { it.job.cancel(CancellationException("disconnected")) }
        return nextSession
    }

    override fun close() {
        val (jobToCancel, receiversToCancel, entries) = synchronized(lock) {
            if (closed) return
            closed = true
            val serve = serveJob.also { serveJob = null }
            val receivers = retireActiveReceiversLocked()
            val old = activeSession.also { activeSession = null }
            old?.active = false
            directSession?.active = false
            directSession = null
            sessionGeneration++
            val active = old?.let { session ->
                session.pendingCancels.clear()
                session.installations.clear()
                session.inFlight.values.toList().also { session.inFlight.clear() }
            }.orEmpty()
            transport.discardPending(CHANNEL)
            Triple(serve, receivers, active)
        }
        jobToCancel?.cancel(CancellationException("health bridge closed"))
        receiversToCancel.forEach { it.cancel(CancellationException("health bridge closed")) }
        entries.forEach { it.job.cancel(CancellationException("health bridge closed")) }
    }

    internal suspend fun handleCall(call: DeviceRelayCall): DeviceRelayResult =
        handleCallInternal(call, session = null)

    private suspend fun handleCallInternal(call: DeviceRelayCall, session: SessionState?): DeviceRelayResult {
        val origin = call.origin ?: return failure(
            "origin_binding_required",
            "A verified host origin is required for health-read",
        )
        val originFailure = validateOrigin(origin, CALL_OPERATION)
        if (originFailure != null) return originFailure
        if (!online()) return failure("unavailable", "The phone is offline; no Health read was attempted")
        if (!foreground()) {
            return failure("unavailable", "Persona is not in the foreground; open it on the phone to read Health data")
        }

        val request = try {
            HealthReadRequest.parse(call.payload)
        } catch (failure: HealthReadFailure) {
            return failure(failure.code, failure.message ?: "Invalid health query")
        }
        if (request.deviceId != null && request.deviceId != origin.deviceId.raw) {
            return failure("invalid_query", "device_id does not match this phone")
        }

        val installation = stateFor(origin.installationKey, session)
        val snapshotAt = now()
        return installation.mutex.withLock {
            try {
                when (request.op) {
                    HealthReadOp.CAPABILITIES -> capabilities(installation, snapshotAt)
                    HealthReadOp.SUMMARIES -> readSummaries(installation, request, snapshotAt)
                    HealthReadOp.RECORDS -> readRecords(installation, request, snapshotAt)
                    HealthReadOp.CHANGES -> readChanges(installation, request, snapshotAt)
                    HealthReadOp.WORKOUTS -> readWorkouts(installation, request, snapshotAt)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: HealthCursorExpiredException) {
                request.cursor?.let { invalidateCursor(installation, it) }
                failure(
                    "cursor_expired",
                    "The Health Connect cursor or change token expired; restart the same query without a cursor. " +
                        "For incremental changes, the new cursor establishes a fresh checkpoint; use records to reread a time window.",
                )
            } catch (_: SecurityException) {
                failure("permission_denied", "Health Connect permission was revoked; grant read access in Persona's Health settings")
            } catch (failure: HealthReadFailure) {
                failure(failure.code, failure.message ?: "Health read failed")
            } catch (_: Exception) {
                failure("unavailable", "Health Connect could not complete the read")
            }
        }
    }

    private fun hasValidOriginClaims(origin: DeviceRelayOriginBinding, expectedOperation: String): Boolean =
        origin.version == 1 &&
            origin.installationGeneration > 0 &&
            origin.managerId.raw.length in 1..64 &&
            origin.installationId.raw.length in 32..64 &&
            origin.channel == CHANNEL &&
            origin.deviceId.raw == deviceId &&
            origin.operation == expectedOperation &&
            origin.scope == "device.relay:$CHANNEL" &&
            origin.issuedAt > Instant.EPOCH &&
            !origin.issuedAt.isAfter(origin.expiresAt)

    private fun validateOrigin(
        origin: DeviceRelayOriginBinding,
        expectedOperation: String,
        currentTime: Instant = now(),
    ): DeviceRelayResult? {
        if (!hasValidOriginClaims(origin, expectedOperation)) {
            return failure("origin_binding_invalid", "The health-read origin binding is invalid")
        }
        if (!origin.expiresAt.isAfter(currentTime)) {
            return failure("origin_binding_expired", "The health-read origin binding has expired")
        }
        return null
    }

    private suspend fun capabilities(installation: InstallationState, snapshotAt: Instant): DeviceRelayResult {
        val service = gateway.serviceState()
        if (service != HealthServiceState.AVAILABLE) {
            return failure("unavailable", "Health Connect is not available on this phone")
        }
        val granted = gateway.grantedPermissions()
        // Go's Device.Availability treats any non-granted overall permission as unusable, which would block
        // granted types when the person refused others. Keep the device usable whenever at least one type is
        // readable; each requested type is authorized separately below.
        val anyGranted = HealthReadType.all.any { it.readPermission in granted }
        val (permission, availability) = if (anyGranted) {
            "granted" to "ready"
        } else {
            "unknown" to "permission_required"
        }
        installation.permission = permission
        installation.availability = availability
        installation.lastSnapshot = snapshotAt
        return DeviceRelayResult.ok(
            capabilitiesJson(deviceId, deviceName, permission, availability, granted, snapshotAt),
        )
    }

    private suspend fun readGrants(): Set<String> {
        val service = gateway.serviceState()
        if (service != HealthServiceState.AVAILABLE) {
            throw HealthReadFailure("unavailable", "Health Connect is not available on this phone")
        }
        return gateway.grantedPermissions()
    }

    private fun authorizeTypes(
        installation: InstallationState,
        types: List<HealthReadType>,
        granted: Set<String>,
        snapshotAt: Instant,
    ) {
        val missing = types.filter { it.readPermission !in granted }
        installation.permission = when {
            missing.isEmpty() -> "granted"
            missing.size == types.size -> "denied"
            else -> "unknown"
        }
        installation.availability = when {
            missing.isEmpty() -> "ready"
            missing.size == types.size -> "permission_denied"
            else -> "permission_required"
        }
        installation.lastSnapshot = snapshotAt
        if (missing.isNotEmpty()) {
            val code = if (missing.size == types.size) "permission_denied" else "permission_required"
            throw HealthReadFailure(
                code,
                "Persona does not have the requested Health read permission: ${missing.joinToString { it.wire }}",
            )
        }
    }

    /** Empty `types` means every granted type; a cursor keeps the exact type set of its original page. */
    private fun effectiveTypes(
        request: HealthReadRequest,
        existing: CursorEntry?,
        granted: Set<String>,
    ): List<HealthReadType> {
        val requested = request.types.orEmpty()
        if (requested.isNotEmpty()) return requested
        if (existing != null) return existing.types
        val grantedTypes = HealthReadType.all.filter { it.readPermission in granted }
        return grantedTypes.ifEmpty { HealthReadType.all }
    }

    private suspend fun readSummaries(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.SUMMARIES)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursorState = existing?.state as? SummaryCursor
        val all = cursorState?.items ?: types.mapNotNull { type ->
            val value = gateway.summary(type, window.start, window.end) ?: return@mapNotNull null
            summaryJson(type, value, window, snapshotAt)
        }
        val offset = cursorState?.offset ?: 0
        val end = minOf(all.size, offset + request.limit)
        val pageItems = all.subList(offset, end)
        val hasMore = end < all.size
        val next = updateCursor(
            installation, request, existing, HealthReadOp.SUMMARIES, types, window,
            SummaryCursor(all, end), hasMore,
        )
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(pageItems), next, hasMore, snapshotAt),
        )
    }

    private suspend fun readRecords(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.RECORDS)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = (existing?.state as? RecordCursor) ?: RecordCursor(types).also { cursor ->
            cursor.typeStates.putAll(types.associateWith { RecordTypeState() })
        }
        fillRecords(cursor, window, request.limit)
        val sorted = cursor.pending.sortedWith(
            compareBy<HealthRecordItem> { it.start }.thenBy { it.id }.thenBy { it.type.wire },
        )
        val count = minOf(request.limit, sorted.size)
        val page = sorted.take(count)
        cursor.pending.clear()
        cursor.pending.addAll(sorted.drop(count))
        val hasMore = cursor.pending.isNotEmpty() || cursor.typeStates.values.any { it.token != null }
        val next = updateCursor(
            installation, request, existing, HealthReadOp.RECORDS, types, window, cursor, hasMore,
        )
        val items = page.map { it.toJson(deviceId, snapshotAt) }
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(items), next, hasMore, snapshotAt),
        )
    }

    private suspend fun fillRecords(cursor: RecordCursor, window: HealthWindow, limit: Int) {
        suspend fun fetch(type: HealthReadType, token: String?) {
            val batch = gateway.readRecords(type, window.start, window.end, limit, token)
            cursor.pending += batch.items.filter { window.containsStart(it.start) }
            cursor.typeStates[type]?.token = batch.nextPageToken
            cursor.typeStates[type]?.initialized = true
        }
        if (!cursor.initialized) {
            for (type in cursor.types) fetch(type, null)
            cursor.initialized = true
        }
        // Refill types that ran dry before taking a page, so records from another type's next page are not ordered
        // behind this page. Bound the loop by the number of types and the requested page size.
        var rounds = 0
        while (rounds < MAX_FILL_ROUNDS) {
            var fetched = false
            for (type in cursor.types) {
                val state = cursor.typeStates[type] ?: continue
                if (cursor.pending.any { it.type == type }) continue
                val token = state.token ?: continue
                fetch(type, token)
                fetched = true
            }
            if (!fetched || cursor.pending.size >= limit) break
            rounds++
        }
    }

    private suspend fun readChanges(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.CHANGES)
        val types = effectiveTypes(request, existing, granted)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = (existing?.state as? ChangeCursor) ?: ChangeCursor(types)
        if (cursor.baseline && cursor.typeStates.isEmpty()) {
            for (type in types) {
                cursor.typeStates[type] = ChangeTypeState(gateway.createChangesToken(type))
            }
            cursor.baseline = false
            val next = updateCursor(
                installation, request, existing, HealthReadOp.CHANGES, types, window, cursor, true,
            )
            return DeviceRelayResult.ok(
                pageJson(
                    deviceId, window, buildJsonArray { }, next, false, snapshotAt,
                    extra = mapOf("baseline" to JsonPrimitive(true)),
                ),
            )
        }

        for (type in types) {
            if (cursor.pending.any { it.type == type }) continue
            val state = cursor.typeStates[type] ?: continue
            val batch = try {
                gateway.readChanges(type, state.token)
            } catch (expired: HealthCursorExpiredException) {
                throw expired
            }
            state.token = batch.nextChangesToken
            state.lastHasMore = batch.hasMore
            // This is an active change-token stream: the checkpoint only moves forward, so filtering later
            // upserts by the original page's fixed `end` would drop them forever. Tokens already bound the
            // stream's start; deletions have no modification timestamp and are included as well.
            cursor.pending += batch.items
        }
        val sorted = cursor.pending.sortedWith(
            compareBy<HealthChangeItem> { it.changedAt ?: Instant.MAX }
                .thenBy { it.record?.id ?: it.deletedRecordId.orEmpty() }
                .thenBy { it.type.wire },
        )
        val count = minOf(request.limit, sorted.size)
        val page = sorted.take(count)
        cursor.pending.clear()
        cursor.pending.addAll(sorted.drop(count))
        val hasMore = cursor.pending.isNotEmpty() || cursor.typeStates.values.any { it.lastHasMore }
        // Changes always return a cursor: even after an empty poll, the next request continues from these tokens.
        val next = updateCursor(
            installation, request, existing, HealthReadOp.CHANGES, types, window, cursor, true,
        )
        val items = page.map { it.toJson(deviceId, snapshotAt) }
        return DeviceRelayResult.ok(pageJson(deviceId, window, jsonArray(items), next, hasMore, snapshotAt))
    }

    private suspend fun readWorkouts(
        installation: InstallationState,
        request: HealthReadRequest,
        snapshotAt: Instant,
    ): DeviceRelayResult {
        val requested = request.types.orEmpty()
        if (requested.any { it != HealthReadType.WORKOUT }) {
            throw HealthReadFailure("invalid_query", "workouts accepts only the workout data type")
        }
        val types = listOf(HealthReadType.WORKOUT)
        val granted = readGrants()
        val existing = findCursor(installation, request, HealthReadOp.WORKOUTS)
        authorizeTypes(installation, types, granted, snapshotAt)
        val window = windowFor(request, existing)
        val cursor = existing?.state as? WorkoutCursor
        val batch = gateway.readWorkouts(window.start, window.end, request.limit, cursor?.pageToken)
        val hasMore = batch.nextPageToken != null
        val next = updateCursor(
            installation, request, existing, HealthReadOp.WORKOUTS, types, window,
            WorkoutCursor(batch.nextPageToken), hasMore,
        )
        return DeviceRelayResult.ok(
            pageJson(deviceId, window, jsonArray(batch.items), next, hasMore, snapshotAt),
        )
    }

    private fun findCursor(
        installation: InstallationState,
        request: HealthReadRequest,
        op: HealthReadOp,
    ): CursorEntry? {
        val cursorText = request.cursor ?: return null
        val entry = synchronized(installation) { installation.cursors[cursorText] }
            ?: throw HealthCursorExpiredException("The cursor is unknown, expired, or belongs to another installation")
        if (entry.op != op) throw HealthReadFailure("invalid_query", "cursor belongs to a different operation")
        if (!request.types.isNullOrEmpty() && request.types.toSet() != entry.types.toSet()) {
            throw HealthReadFailure("invalid_query", "cursor belongs to different health data types")
        }
        return entry
    }

    private fun windowFor(request: HealthReadRequest, existing: CursorEntry?): HealthWindow {
        if (existing == null) return normalizeWindow(request.start, request.end, now())
        // Go's normalizeQuery fills fresh default start/end on a cursor-only continuation. Those are not explicit
        // window changes: the cursor belongs to the first page's frozen window, which continues to bound reads.
        return existing.window
    }

    private fun updateCursor(
        installation: InstallationState,
        request: HealthReadRequest,
        existing: CursorEntry?,
        op: HealthReadOp,
        types: List<HealthReadType>,
        window: HealthWindow,
        state: CursorState,
        keep: Boolean,
    ): String? {
        synchronized(installation) {
            val token = existing?.let { entry ->
                // The entry is already stored under its original token; replace the mutable state in place.
                val found = installation.cursors.entries.firstOrNull { it.value === entry }
                if (found != null) {
                    if (keep) found.setValue(CursorEntry(op, types, window, state)) else installation.cursors.remove(found.key)
                    found.key
                } else {
                    null
                }
            }
            if (!keep) return null
            if (token != null && installation.cursors.containsKey(token)) return token
            val newToken = "hc1_${UUID.randomUUID().toString().replace("-", "")}"
            installation.cursors[newToken] = CursorEntry(op, types, window, state)
            while (installation.cursors.size > MAX_CURSORS_PER_INSTALLATION) {
                val eldest = installation.cursors.keys.firstOrNull() ?: break
                installation.cursors.remove(eldest)
            }
            return newToken
        }
    }

    private fun invalidateCursor(installation: InstallationState, cursor: String) {
        synchronized(installation) { installation.cursors.remove(cursor) }
    }

    private fun stateFor(
        key: DeviceRelayOriginBinding.InstallationKey,
        session: SessionState?,
    ): InstallationState = synchronized(lock) {
        if (closed) {
            throw CancellationException("health bridge closed")
        }
        val owner = if (session != null) {
            if (!session.active || activeSession !== session) {
                throw CancellationException("health bridge session closed")
            }
            session
        } else {
            activeSession ?: directSession ?: SessionState(++sessionGeneration, null).also { directSession = it }
        }
        // A reinstalled generation must never inherit the previous epoch's cursors or authorization snapshot.
        owner.installations.keys.removeAll { old ->
            old.managerId == key.managerId &&
                old.installationId == key.installationId &&
                old.installationGeneration != key.installationGeneration
        }
        owner.installations.getOrPut(key) { InstallationState() }.also {
            while (owner.installations.size > MAX_INSTALLATION_STATES) {
                val eldest = owner.installations.keys.firstOrNull() ?: break
                owner.installations.remove(eldest)
            }
        }
    }

    internal fun authorizationFor(key: DeviceRelayOriginBinding.InstallationKey): Pair<String, String>? =
        synchronized(lock) {
            (activeSession ?: directSession)?.installations?.get(key)?.let { it.permission to it.availability }
        }

    internal fun installationCount(): Int = synchronized(lock) {
        (activeSession ?: directSession)?.installations?.size ?: 0
    }

    internal fun pendingCancelCount(): Int = synchronized(lock) {
        val session = activeSession ?: return 0
        prunePendingCancelsLocked(session, now())
        session.pendingCancels.size
    }

    internal fun inFlightCount(): Int = synchronized(lock) { activeSession?.inFlight?.size ?: 0 }

    private fun summaryJson(
        type: HealthReadType,
        value: Double,
        window: HealthWindow,
        snapshotAt: Instant,
    ): JsonObject = buildJsonObject {
        put("type", type.wire)
        put("unit", type.unit)
        put("value", if (value.isFinite()) value else 0.0)
        put("start", window.start.toString())
        put("end", window.end.toString())
        put("source", "health_connect")
        put("snapshot_at", snapshotAt.toString())
    }

    private fun failure(code: String, message: String): DeviceRelayResult =
        DeviceRelayResult.error(code, message)

    private fun jsonArray(items: List<JsonObject>): JsonArray = buildJsonArray {
        items.forEach { add(it) }
    }

    internal companion object {
        const val CHANNEL = "health-read"
        const val CALL_OPERATION = "device.relay.call"
        const val CANCEL_OPERATION = "device.relay.cancel"
        const val MAX_CURSORS_PER_INSTALLATION = 16
        const val MAX_INSTALLATION_STATES = 32
        const val MAX_PENDING_CANCELS = 64
        const val MAX_FILL_ROUNDS = 4
        val PENDING_CANCEL_TTL: Duration = Duration.ofSeconds(60)
    }
}

/** Production factory: Health Connect reads plus the app's current foreground and socket state. */
fun createHealthReadBridge(
    context: Context,
    connection: HubConnection,
    transport: DeviceRelayTransport,
    scope: CoroutineScope,
    deviceId: String,
    deviceName: String,
    appVersion: String,
    foreground: () -> Boolean,
): HealthReadBridge = HealthReadBridge(
    transport = transport,
    connection = connection,
    deviceId = deviceId,
    deviceName = deviceName,
    appVersion = appVersion,
    gateway = HealthConnectReadGateway(context.applicationContext),
    scope = scope,
    foreground = foreground,
    online = { connection.currentHello.value != null },
    now = { Instant.now() },
)
