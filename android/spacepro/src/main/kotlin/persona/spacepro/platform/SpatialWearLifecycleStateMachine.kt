package persona.spacepro.platform

/**
 * Pure Kotlin wear/wake lifecycle state machine for the PICO Space Pro resident service.
 *
 * No `android.*` types here so the whole lifecycle is unit-testable on the JVM. The Android service only feeds
 * screen/connection events and executes the returned [WearEffect]s (wake lock lease, notification, hub messages).
 *
 * Timeline constants come from the PICO Space Pro measurements (2026-12-29):
 * - Screen off waits 10 s before declaring the headset off-head.
 * - Declaring off-head holds a short wake lock capped at 3 s to send `off_head`, then lets the device deep-sleep.
 * - Re-wearing renders the local cache within 100 ms (buttons disabled, "checking"), then probes the old connection
 *   for at most 800 ms before rebuilding it, and aligns with the hub's pending cards.
 * - A worn headset reports a wearing heartbeat every 15 s with a 45 s time-to-live.
 * - More than 3 pending cards collapse into a single summary card.
 */
internal enum class WearPhase {
    /** Boot or package replacement, before the screen and connection state are known. */
    Starting,
    /** Screen on, connected and aligned: the headset is the preferred alert surface. */
    WearingOnline,
    /** Checking the cache and probing/rebuilding the hub connection after a re-wear or a connection loss. */
    ReconnectingSync,
    /** Screen just went off; waiting for the 10 s off-head hand-off. */
    JustRemoved,
    /** Off head; the phone owns alerts while the device may deep-sleep. */
    ScreenOffSleep,
}

internal enum class PendingCardKind { Decision, Completed, Other }

internal data class HeadsetPendingCard(
    val id: String,
    val kind: PendingCardKind,
    val title: String = "",
)

internal data class BacklogSummary(
    val awayDurationMs: Long,
    val totalCount: Int,
    val decisionCount: Int,
    val completedCount: Int,
    val otherCount: Int,
    val displayText: String,
)

internal sealed interface BacklogPresentation {
    data class Individual(val cards: List<HeadsetPendingCard>) : BacklogPresentation
    data class Summary(val summary: BacklogSummary) : BacklogPresentation
}

internal data class WearingStateReport(
    val state: String,
    val canPresent: Boolean,
    val seq: Long,
    val ttlMs: Long = SpatialWearLifecycleStateMachine.HEARTBEAT_TTL_MS,
    val source: String = "screen",
)

internal sealed interface WearEvent {
    data object ScreenOn : WearEvent
    data object ScreenOff : WearEvent
    data class ConnectionChanged(val connected: Boolean) : WearEvent
    data class CardsAligned(val cards: List<HeadsetPendingCard>) : WearEvent
    data class PendingCardsFetched(val cards: List<HeadsetPendingCard>) : WearEvent
    data object ProbeFailed : WearEvent
    data class ChargingChanged(val charging: Boolean) : WearEvent
}

internal sealed interface WearEffect {
    data class PublishWearingState(val report: WearingStateReport) : WearEffect
    data class SendWearingHeartbeat(val report: WearingStateReport) : WearEffect
    data class ScheduleWearingHeartbeat(val intervalMs: Long) : WearEffect
    data class DisplayCachedChecking(
        val cards: List<HeadsetPendingCard>,
        val disabled: Boolean,
        val mustRenderWithinMs: Long,
    ) : WearEffect
    data object CancelLocalChecking : WearEffect
    data class ProbeExistingConnection(val timeoutMs: Long) : WearEffect
    data object FetchPendingCards : WearEffect
    data class RebuildConnection(val reason: String) : WearEffect
    data class PresentPendingCards(val presentation: BacklogPresentation) : WearEffect
    data class AcquireShortWakeLock(val timeoutMs: Long) : WearEffect
    data object ReleaseWakeLock : WearEffect
    data object ReleaseLocalReminders : WearEffect
    data object CancelWearingHeartbeat : WearEffect
}

internal class SpatialWearLifecycleStateMachine(
    private val clock: () -> Long,
) {
    var phase: WearPhase = WearPhase.Starting
        private set

    val canPresent: Boolean
        get() = phase == WearPhase.WearingOnline

    var lastReport: WearingStateReport? = null
        private set

    var cachedCards: List<HeadsetPendingCard> = emptyList()
        private set

    var isCharging: Boolean = false
        private set

    var seq: Long = 0L
        private set

    private var screenOn: Boolean = false
    private var connectionReady: Boolean = false
    private var awaySinceMs: Long? = null
    private var offHeadDeadlineMs: Long? = null
    private var wakeLockReleaseAtMs: Long? = null
    private var probeDeadlineMs: Long? = null
    private var probeTimedOut: Boolean = false
    private var nextHeartbeatAtMs: Long? = null
    private var checkingVisible: Boolean = false

    fun onEvent(event: WearEvent, nowMs: Long = clock()): List<WearEffect> = when (event) {
        WearEvent.ScreenOn -> onScreenOn(nowMs)
        WearEvent.ScreenOff -> onScreenOff(nowMs)
        is WearEvent.ConnectionChanged -> onConnectionChanged(event.connected, nowMs)
        is WearEvent.CardsAligned -> onCardsAligned(event.cards, nowMs)
        is WearEvent.PendingCardsFetched -> {
            cachedCards = event.cards
            emptyList()
        }
        WearEvent.ProbeFailed -> onProbeFailed()
        is WearEvent.ChargingChanged -> {
            isCharging = event.charging
            emptyList()
        }
    }

    fun onTick(nowMs: Long = clock()): List<WearEffect> {
        val effects = mutableListOf<WearEffect>()
        when (phase) {
            WearPhase.WearingOnline -> {
                val due = nextHeartbeatAtMs
                if (due != null && nowMs >= due) {
                    effects += WearEffect.SendWearingHeartbeat(publish("on_head", canPresent = true))
                    nextHeartbeatAtMs = nowMs + HEARTBEAT_INTERVAL_MS
                }
            }
            WearPhase.ReconnectingSync -> {
                val deadline = probeDeadlineMs
                if (!probeTimedOut && deadline != null && nowMs >= deadline) {
                    probeTimedOut = true
                    effects += WearEffect.RebuildConnection(PROBE_TIMEOUT_REASON)
                }
            }
            WearPhase.JustRemoved -> {
                val deadline = offHeadDeadlineMs
                if (deadline != null && nowMs >= deadline) {
                    effects += WearEffect.AcquireShortWakeLock(SHORT_WAKE_LOCK_MS)
                    effects += WearEffect.PublishWearingState(publish("off_head", canPresent = false))
                    effects += WearEffect.ReleaseLocalReminders
                    phase = WearPhase.ScreenOffSleep
                    offHeadDeadlineMs = null
                    wakeLockReleaseAtMs = nowMs + SHORT_WAKE_LOCK_MS
                }
            }
            WearPhase.ScreenOffSleep -> {
                val releaseAt = wakeLockReleaseAtMs
                if (releaseAt != null && nowMs >= releaseAt) {
                    wakeLockReleaseAtMs = null
                    effects += WearEffect.ReleaseWakeLock
                }
            }
            WearPhase.Starting -> Unit
        }
        return effects
    }

    /** The next moment [onTick] has state to change, or null when an external event drives the next transition. */
    fun nextDeadlineMs(): Long? = when (phase) {
        WearPhase.Starting -> null
        WearPhase.WearingOnline -> nextHeartbeatAtMs
        WearPhase.ReconnectingSync -> if (!probeTimedOut) probeDeadlineMs else null
        WearPhase.JustRemoved -> offHeadDeadlineMs
        WearPhase.ScreenOffSleep -> wakeLockReleaseAtMs
    }

    fun isCheckingLocalCache(): Boolean = phase == WearPhase.ReconnectingSync && checkingVisible

    /**
     * Aligns the hub's pending cards with the headset: at most [BACKLOG_SUMMARY_THRESHOLD] cards stay individual; a
     * larger backlog collapses into one summary card so re-wearing never floods the view.
     */
    fun backlogPresentation(cards: List<HeadsetPendingCard>, awayDurationMs: Long): BacklogPresentation {
        if (cards.size <= BACKLOG_SUMMARY_THRESHOLD) return BacklogPresentation.Individual(cards)
        val decisions = cards.count { it.kind == PendingCardKind.Decision }
        val completed = cards.count { it.kind == PendingCardKind.Completed }
        val other = cards.size - decisions - completed
        return BacklogPresentation.Summary(
            BacklogSummary(
                awayDurationMs = awayDurationMs.coerceAtLeast(0L),
                totalCount = cards.size,
                decisionCount = decisions,
                completedCount = completed,
                otherCount = other,
                displayText = formatBacklogSummary(awayDurationMs, decisions, completed, other),
            ),
        )
    }

    private fun onScreenOn(nowMs: Long): List<WearEffect> {
        screenOn = true
        return when (phase) {
            WearPhase.Starting -> if (connectionReady) enterWearingOnline(nowMs) else emptyList()
            WearPhase.WearingOnline, WearPhase.ReconnectingSync -> emptyList()
            WearPhase.JustRemoved, WearPhase.ScreenOffSleep -> enterReconnecting(nowMs)
        }
    }

    private fun onScreenOff(nowMs: Long): List<WearEffect> {
        if (!screenOn && (phase == WearPhase.ScreenOffSleep || phase == WearPhase.JustRemoved)) return emptyList()
        screenOn = false
        return when (phase) {
            WearPhase.Starting -> {
                phase = WearPhase.ScreenOffSleep
                awaySinceMs = nowMs
                clearWearTimers()
                listOf(WearEffect.PublishWearingState(publish("unknown", canPresent = false)))
            }
            WearPhase.WearingOnline, WearPhase.ReconnectingSync -> enterJustRemoved(nowMs)
            WearPhase.JustRemoved, WearPhase.ScreenOffSleep -> emptyList()
        }
    }

    private fun onConnectionChanged(connected: Boolean, nowMs: Long): List<WearEffect> {
        connectionReady = connected
        return when (phase) {
            WearPhase.Starting -> if (connected && screenOn) enterWearingOnline(nowMs) else emptyList()
            WearPhase.WearingOnline -> {
                if (connected) {
                    emptyList()
                } else {
                    awaySinceMs = nowMs
                    val effects = mutableListOf<WearEffect>(
                        WearEffect.PublishWearingState(publish("on_head", canPresent = false)),
                    )
                    effects += enterReconnecting(nowMs)
                    effects
                }
            }
            WearPhase.ReconnectingSync, WearPhase.JustRemoved, WearPhase.ScreenOffSleep -> emptyList()
        }
    }

    private fun onCardsAligned(cards: List<HeadsetPendingCard>, nowMs: Long): List<WearEffect> {
        cachedCards = cards
        return when (phase) {
            WearPhase.ReconnectingSync -> {
                val away = awaySinceMs?.let { (nowMs - it).coerceAtLeast(0L) } ?: 0L
                enterWearingOnline(nowMs, backlogPresentation(cards, away))
            }
            WearPhase.WearingOnline -> emptyList()
            WearPhase.Starting, WearPhase.JustRemoved, WearPhase.ScreenOffSleep -> emptyList()
        }
    }

    private fun onProbeFailed(): List<WearEffect> {
        if (phase != WearPhase.ReconnectingSync || probeTimedOut) return emptyList()
        probeTimedOut = true
        return listOf(WearEffect.RebuildConnection(PROBE_FAILED_REASON))
    }

    private fun enterWearingOnline(
        nowMs: Long,
        presentation: BacklogPresentation? = null,
    ): List<WearEffect> {
        phase = WearPhase.WearingOnline
        awaySinceMs = null
        probeDeadlineMs = null
        probeTimedOut = false
        offHeadDeadlineMs = null
        wakeLockReleaseAtMs = null
        nextHeartbeatAtMs = nowMs + HEARTBEAT_INTERVAL_MS
        val effects = mutableListOf<WearEffect>()
        if (checkingVisible) {
            checkingVisible = false
            effects += WearEffect.CancelLocalChecking
        }
        if (presentation != null) effects += WearEffect.PresentPendingCards(presentation)
        effects += WearEffect.PublishWearingState(publish("on_head", canPresent = true))
        effects += WearEffect.ScheduleWearingHeartbeat(HEARTBEAT_INTERVAL_MS)
        return effects
    }

    private fun enterJustRemoved(nowMs: Long): List<WearEffect> {
        phase = WearPhase.JustRemoved
        awaySinceMs = awaySinceMs ?: nowMs
        offHeadDeadlineMs = nowMs + SCREEN_OFF_HANDOFF_DELAY_MS
        probeDeadlineMs = null
        probeTimedOut = false
        nextHeartbeatAtMs = null
        checkingVisible = false
        val effects = mutableListOf<WearEffect>()
        effects += WearEffect.CancelWearingHeartbeat
        effects += WearEffect.PublishWearingState(publish("unknown", canPresent = false))
        return effects
    }

    private fun enterReconnecting(nowMs: Long): List<WearEffect> {
        phase = WearPhase.ReconnectingSync
        awaySinceMs = awaySinceMs ?: nowMs
        probeDeadlineMs = nowMs + PROBE_TIMEOUT_MS
        probeTimedOut = false
        offHeadDeadlineMs = null
        nextHeartbeatAtMs = null
        val effects = mutableListOf<WearEffect>()
        val releaseAt = wakeLockReleaseAtMs
        if (releaseAt != null) {
            wakeLockReleaseAtMs = null
            effects += WearEffect.ReleaseWakeLock
        }
        checkingVisible = true
        effects += WearEffect.DisplayCachedChecking(
            cards = cachedCards,
            disabled = true,
            mustRenderWithinMs = CACHE_CHECKING_DEADLINE_MS,
        )
        effects += WearEffect.ProbeExistingConnection(PROBE_TIMEOUT_MS)
        effects += WearEffect.FetchPendingCards
        return effects
    }

    private fun clearWearTimers() {
        offHeadDeadlineMs = null
        probeDeadlineMs = null
        probeTimedOut = false
        nextHeartbeatAtMs = null
        checkingVisible = false
    }

    private fun publish(state: String, canPresent: Boolean): WearingStateReport {
        seq += 1
        return WearingStateReport(
            state = state,
            canPresent = canPresent,
            seq = seq,
            ttlMs = HEARTBEAT_TTL_MS,
            source = "screen",
        ).also { lastReport = it }
    }

    private fun formatBacklogSummary(
        awayDurationMs: Long,
        decisions: Int,
        completed: Int,
        other: Int,
    ): String {
        val parts = buildList {
            if (decisions > 0) add("$decisions 件要你决定") // i18n-ignore: on-device summary text shown on headset
            if (completed > 0) add("$completed 件已完成") // i18n-ignore: on-device summary text shown on headset
            if (other > 0) add("$other 件提醒") // i18n-ignore: on-device summary text shown on headset
        }
        val detail = if (parts.isEmpty()) "没有待处理事项" else parts.joinToString("，") // i18n-ignore: on-device summary text shown on headset
        return "${formatAwayDuration(awayDurationMs)}：$detail" // i18n-ignore: on-device summary text shown on headset
    }

    companion object {
        const val SCREEN_OFF_HANDOFF_DELAY_MS: Long = 10_000L
        const val SHORT_WAKE_LOCK_MS: Long = 3_000L
        const val REWEAR_FAST_WINDOW_MS: Long = 3_000L
        const val CACHE_CHECKING_DEADLINE_MS: Long = 100L
        const val PROBE_TIMEOUT_MS: Long = 800L
        const val HEARTBEAT_INTERVAL_MS: Long = 15_000L
        const val HEARTBEAT_TTL_MS: Long = 45_000L
        const val BACKLOG_SUMMARY_THRESHOLD: Int = 3
        const val PROBE_TIMEOUT_REASON: String = "probe_timeout"
        const val PROBE_FAILED_REASON: String = "probe_failed"
    }
}

internal fun formatAwayDuration(awayDurationMs: Long): String {
    val clamped = awayDurationMs.coerceAtLeast(0L)
    if (clamped < 60_000L) return "离开不到 1 分钟" // i18n-ignore: on-device summary text shown on headset
    val totalMinutes = clamped / 60_000L
    if (totalMinutes < 60L) return "离开 $totalMinutes 分钟" // i18n-ignore: on-device summary text shown on headset
    val hours = totalMinutes / 60L
    val minutes = totalMinutes % 60L
    return if (minutes == 0L) "离开 $hours 小时" else "离开 $hours 小时 $minutes 分钟" // i18n-ignore: on-device summary text shown on headset
}
