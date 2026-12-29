package persona.spacepro.platform

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.os.BatteryManager
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.os.SystemClock
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.WorkspaceMode

/** Hooks for the connection/presentation layer without coupling the service to window code. */
internal interface SpatialHubListener {
    fun onWearingState(report: WearingStateReport) {}
    fun onWearingHeartbeat(report: WearingStateReport) {}
    fun onLocalCacheChecking(cards: List<HeadsetPendingCard>, disabled: Boolean) {}
    fun onLocalCacheInteractive() {}
    fun onProbeRequested(timeoutMs: Long) {}
    fun onRebuildRequested(reason: String) {}
    fun onFetchPendingCardsRequested() {}
    fun onPendingCards(presentation: BacklogPresentation) {}
    fun onReleaseLocalReminders() {}
}

/**
 * Resident `specialUse` foreground service for the PICO Space Pro headset.
 *
 * It only keeps the hub connection alive and drives [SpatialWearLifecycleStateMachine]. The `microphone` foreground
 * service type is never declared here and never attached at boot: microphone capture is attached on demand only
 * while the person is actually speaking and removed right after.
 *
 * Screen-off waits 10 s, then holds a wake lock for at most 3 s to publish `off_head` and hands alerts to the phone;
 * re-wearing renders the cached cards with interaction disabled within 100 ms and probes the old connection for at
 * most 800 ms before rebuilding and aligning with the hub.
 */
class SpatialHubService : Service() {
    private val mainHandler = Handler(Looper.getMainLooper())
    private val lock = Any()
    private lateinit var machine: SpatialWearLifecycleStateMachine
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var connectionJob: Job? = null
    private var wakeLock: PowerManager.WakeLock? = null
    private var screenReceiverRegistered = false
    private var powerReceiverRegistered = false
    private var lastNotificationText: String? = null

    private val tickRunnable = Runnable { tick() }

    private val screenReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            when (intent.action) {
                Intent.ACTION_SCREEN_ON -> submit(WearEvent.ScreenOn)
                Intent.ACTION_SCREEN_OFF -> submit(WearEvent.ScreenOff)
            }
        }
    }

    private val powerReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            when (intent.action) {
                Intent.ACTION_POWER_CONNECTED -> submit(WearEvent.ChargingChanged(true))
                Intent.ACTION_POWER_DISCONNECTED -> submit(WearEvent.ChargingChanged(false))
            }
        }
    }

    override fun onCreate() {
        super.onCreate()
        active = this
        ensureChannel()
        machine = SpatialWearLifecycleStateMachine { SystemClock.elapsedRealtime() }
        val powerManager = getSystemService(PowerManager::class.java)
        val interactive = powerManager?.isInteractive ?: true
        screenReceiverRegistered = registerReceiverSafely(
            screenReceiver,
            IntentFilter().apply {
                addAction(Intent.ACTION_SCREEN_ON)
                addAction(Intent.ACTION_SCREEN_OFF)
            },
        )
        powerReceiverRegistered = registerReceiverSafely(
            powerReceiver,
            IntentFilter().apply {
                addAction(Intent.ACTION_POWER_CONNECTED)
                addAction(Intent.ACTION_POWER_DISCONNECTED)
            },
        )
        submit(if (interactive) WearEvent.ScreenOn else WearEvent.ScreenOff)
        submit(WearEvent.ChargingChanged(readCharging()))
        val connected = runCatching {
            isConnectionOnline(SpatialAppController.shared.state.value.workspaceMode)
        }.getOrDefault(false)
        submit(WearEvent.ConnectionChanged(connected))
        connectionJob = scope.launch {
            val _ = runCatching {
                SpatialAppController.shared.state
                    .map { state -> isConnectionOnline(state.workspaceMode) }
                    .distinctUntilChanged()
                    .collect { online -> submit(WearEvent.ConnectionChanged(online)) }
            }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val text = synchronized(lock) { statusText() }
        try {
            ServiceCompat.startForeground(
                this,
                NOTIFICATION_ID,
                buildNotification(text),
                ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
            )
            lastNotificationText = text
        } catch (failure: RuntimeException) {
            Log.w(TAG, "Foreground promotion failed: ${failure.javaClass.simpleName}")
            stopSelf(startId)
            return START_NOT_STICKY
        }
        return START_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        if (active === this) active = null
        mainHandler.removeCallbacksAndMessages(null)
        connectionJob?.cancel()
        scope.cancel()
        if (screenReceiverRegistered) {
            val _ = runCatching { unregisterReceiver(screenReceiver) }
            screenReceiverRegistered = false
        }
        if (powerReceiverRegistered) {
            val _ = runCatching { unregisterReceiver(powerReceiver) }
            powerReceiverRegistered = false
        }
        releaseWakeLock()
        super.onDestroy()
    }

    private fun submit(event: WearEvent) {
        if (!::machine.isInitialized) return
        val now = SystemClock.elapsedRealtime()
        val effects = synchronized(lock) { machine.onEvent(event, now) }
        applyEffects(effects)
        scheduleNextTick()
    }

    private fun tick() {
        if (!::machine.isInitialized) return
        val now = SystemClock.elapsedRealtime()
        val effects = synchronized(lock) { machine.onTick(now) }
        applyEffects(effects)
        scheduleNextTick()
    }

    private fun scheduleNextTick() {
        mainHandler.removeCallbacks(tickRunnable)
        val now = SystemClock.elapsedRealtime()
        val next = synchronized(lock) { machine.nextDeadlineMs() } ?: return
        val delay = (next - now).coerceAtLeast(0L)
        mainHandler.postDelayed(tickRunnable, delay)
    }

    private fun applyEffects(effects: List<WearEffect>) {
        for (effect in effects) {
            when (effect) {
                is WearEffect.PublishWearingState -> {
                    listener?.onWearingState(effect.report)
                    updateNotification()
                }
                is WearEffect.SendWearingHeartbeat -> listener?.onWearingHeartbeat(effect.report)
                is WearEffect.ScheduleWearingHeartbeat -> Unit // nextDeadlineMs drives the 15 s heartbeat.
                is WearEffect.DisplayCachedChecking -> listener?.onLocalCacheChecking(effect.cards, effect.disabled)
                WearEffect.CancelLocalChecking -> listener?.onLocalCacheInteractive()
                is WearEffect.ProbeExistingConnection -> listener?.onProbeRequested(effect.timeoutMs)
                WearEffect.FetchPendingCards -> listener?.onFetchPendingCardsRequested()
                is WearEffect.RebuildConnection -> listener?.onRebuildRequested(effect.reason)
                is WearEffect.PresentPendingCards -> listener?.onPendingCards(effect.presentation)
                is WearEffect.AcquireShortWakeLock -> acquireShortWakeLock(effect.timeoutMs)
                WearEffect.ReleaseWakeLock -> releaseWakeLock()
                WearEffect.ReleaseLocalReminders -> listener?.onReleaseLocalReminders()
                WearEffect.CancelWearingHeartbeat -> Unit // nextDeadlineMs stops scheduling heartbeats.
            }
        }
    }

    private fun acquireShortWakeLock(timeoutMs: Long) {
        val lease = timeoutMs.coerceIn(1L, SpatialWearLifecycleStateMachine.SHORT_WAKE_LOCK_MS)
        releaseWakeLock()
        val powerManager = getSystemService(PowerManager::class.java) ?: return
        val _ = runCatching {
            wakeLock = powerManager
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, WAKE_LOCK_TAG)
                .apply {
                    setReferenceCounted(false)
                    acquire(lease)
                }
        }
    }

    private fun releaseWakeLock() {
        val held = wakeLock
        wakeLock = null
        if (held != null) {
            val _ = runCatching { if (held.isHeld) held.release() }
        }
    }

    private fun readCharging(): Boolean = runCatching {
        getSystemService(BatteryManager::class.java)?.isCharging == true
    }.getOrDefault(false)

    private fun isConnectionOnline(mode: WorkspaceMode): Boolean =
        (mode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Online

    private fun registerReceiverSafely(receiver: BroadcastReceiver, filter: IntentFilter): Boolean = runCatching {
        ContextCompat.registerReceiver(this, receiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
        true
    }.getOrDefault(false)

    private fun ensureChannel() {
        val manager = getSystemService(NotificationManager::class.java) ?: return
        val channel = NotificationChannel(
            NOTIFICATION_CHANNEL_ID,
            localized(R.string.spacepro_resident_service_channel),
            NotificationManager.IMPORTANCE_LOW,
        ).apply {
            description = localized(R.string.spacepro_resident_service_channel_description)
            setShowBadge(false)
            setSound(null, null)
            enableVibration(false)
        }
        manager.createNotificationChannel(channel)
    }

    private fun updateNotification() {
        val text = statusText()
        if (text == lastNotificationText) return
        lastNotificationText = text
        val manager = getSystemService(NotificationManager::class.java) ?: return
        val _ = runCatching { manager.notify(NOTIFICATION_ID, buildNotification(text)) }
    }

    private fun statusText(): String = localized(
        when (machine.phase) {
            WearPhase.Starting -> R.string.spacepro_resident_service_starting
            WearPhase.WearingOnline -> R.string.spacepro_resident_service_ready
            WearPhase.ReconnectingSync -> R.string.spacepro_resident_service_syncing
            WearPhase.JustRemoved -> R.string.spacepro_resident_service_removing
            WearPhase.ScreenOffSleep -> R.string.spacepro_resident_service_off_head
        },
    )

    /** The language chosen in the app, not the system's: this text sits next to Persona's own windows. */
    private fun localized(id: Int): String = SpatialLocale.wrapBaseContext(this).getString(id)

    private fun buildNotification(text: String): Notification {
        val labelRes = applicationInfo.labelRes
        val title = if (labelRes != 0) getString(labelRes) else "Persona"
        return NotificationCompat.Builder(this, NOTIFICATION_CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_spacepro_assistant)
            .setContentTitle(title)
            .setContentText(text)
            .setOngoing(true)
            .setSilent(true)
            .setOnlyAlertOnce(true)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setVisibility(NotificationCompat.VISIBILITY_PUBLIC)
            .setForegroundServiceBehavior(NotificationCompat.FOREGROUND_SERVICE_IMMEDIATE)
            .build()
    }

    companion object {
        internal const val TAG = "SpatialHubService"
        const val NOTIFICATION_CHANNEL_ID = "persona_spacepro_hub"
        const val NOTIFICATION_ID = 4201
        const val WAKE_LOCK_TAG = "persona:spacepro:hub"

        @Volatile
        internal var listener: SpatialHubListener? = null

        @Volatile
        private var active: SpatialHubService? = null

        /** The hub answered with the current pending cards: leaves the "checking" state. A no-op when not running. */
        internal fun cardsAligned(cards: List<HeadsetPendingCard>) = deliver(WearEvent.CardsAligned(cards))

        internal fun pendingCardsFetched(cards: List<HeadsetPendingCard>) = deliver(WearEvent.PendingCardsFetched(cards))

        internal fun probeFailed() = deliver(WearEvent.ProbeFailed)

        private fun deliver(event: WearEvent) {
            val service = active ?: return
            val _ = service.mainHandler.post { if (active === service) service.submit(event) }
        }

        fun start(context: Context) {
            val app = context.applicationContext
            ContextCompat.startForegroundService(app, Intent(app, SpatialHubService::class.java))
        }

        fun stop(context: Context) {
            val app = context.applicationContext
            app.stopService(Intent(app, SpatialHubService::class.java))
        }
    }
}
