package persona.spacepro.voice.greeting

import android.content.Context
import java.io.File
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import persona.spacepro.voice.BargeInController

internal const val CACHED_GREETING_TIMEOUT_MS = 5_000L
internal const val TTS_INITIALIZATION_TIMEOUT_MS = 8_000L
internal const val TTS_UTTERANCE_TIMEOUT_MS = 8_000L

/** The final audible tier, or interruption when the host explicitly stops the greeting. */
enum class WakeGreetingPlayResult {
    CACHED_AUDIO,
    ANDROID_TTS,
    FALLBACK_CUE,
    INTERRUPTED,
}

internal interface CachedGreetingEngine {
    /** Must return without waiting for preparation or playback. */
    fun start(file: File, onFinished: (Boolean) -> Unit): Boolean

    fun stop()
}

internal interface OfflineGreetingEngine {
    /** onReady means native speak accepted the utterance, not that playback completed. */
    fun start(text: String, onReady: () -> Unit, onFinished: (Boolean) -> Unit): Boolean

    fun stop()
}

internal interface WakeGreetingBargeIn {
    fun startPlayback(generation: Long)

    fun onPlaybackFinished(generation: Long)
}

internal class ControllerWakeGreetingBargeIn(
    private val controller: BargeInController,
) : WakeGreetingBargeIn {
    override fun startPlayback(generation: Long) {
        controller.startPlayback(
            generation,
            streaming = false,
            hardwareAecAvailable = false,
        )
    }

    override fun onPlaybackFinished(generation: Long) = controller.onPlaybackFinished(generation)
}

/**
 * Runs the cache -> offline speech -> earcon fallback without ever waiting for native speech on
 * the caller's thread. Every play request has exactly one terminal callback.
 */
class WakeGreetingPlayer internal constructor(
    private val source: WakeGreetingSource,
    private val scope: CoroutineScope,
    private val bargeIn: WakeGreetingBargeIn,
    private val fallbackCue: () -> Unit,
    private val cachedEngineFactory: () -> CachedGreetingEngine,
    private val offlineEngineFactory: () -> OfflineGreetingEngine,
) {
    internal constructor(
        context: Context,
        scope: CoroutineScope,
        source: WakeGreetingSource,
        bargeIn: BargeInController,
        fallbackCue: () -> Unit,
    ) : this(
        source = source,
        scope = scope,
        bargeIn = ControllerWakeGreetingBargeIn(bargeIn),
        fallbackCue = fallbackCue,
        cachedEngineFactory = { MediaPlayerGreetingEngine(scope) },
        offlineEngineFactory = { SherpaOnnxOfflineGreetingEngine(context.applicationContext, scope) },
    )

    private val lock = Any()
    private var active: PlaybackSession? = null
    private var nextGeneration = Long.MIN_VALUE

    fun playGreeting(text: String, onFinished: (WakeGreetingPlayResult) -> Unit) {
        val cleanText = sanitizeWakeGreetingText(text)
        val (session, previous) = synchronized(lock) {
            val created = PlaybackSession(nextGeneration++, cleanText, onFinished)
            val replaced = active
            active = created
            created to replaced
        }
        previous?.let { finalize(it, WakeGreetingPlayResult.INTERRUPTED) }
        if (!isActive(session)) return
        bargeIn.startPlayback(session.generation)
        if (cleanText.isEmpty()) {
            fallback(session)
            return
        }
        val cached = runCatching { source.findCached(cleanText) }.getOrNull()
        if (cached == null) {
            session.tier = Tier.ANDROID_TTS
            val _ = runCatching { source.prefetch(cleanText) }
            startOfflineEngine(session)
        } else {
            startCachedEngine(session, cached)
        }
    }

    /** Preview uses the same bounded path and also prefetches a missing Hub clip for next time. */
    fun previewGreeting(text: String, onFinished: (WakeGreetingPlayResult) -> Unit = {}) = playGreeting(text, onFinished)

    fun stop() {
        val session = synchronized(lock) {
            active.also { active = null }
        } ?: return
        finalize(session, WakeGreetingPlayResult.INTERRUPTED)
    }

    private fun startCachedEngine(session: PlaybackSession, file: File) {
        val engine = cachedEngineFactory()
        val accepted = synchronized(lock) {
            if (active !== session) return@synchronized false
            session.tier = Tier.CACHED_AUDIO
            session.cachedFile = file
            session.cachedEngine = engine
            true
        }
        if (!accepted) {
            engine.stop()
            return
        }
        armWatchdog(session, CACHED_GREETING_TIMEOUT_MS) { onCachedFailure(session) }
        val started = runCatching {
            engine.start(file) { success -> onCachedFinished(session, success) }
        }.getOrDefault(false)
        if (!started) onCachedFailure(session)
        if (!isActive(session)) engine.stop()
    }

    private fun onCachedFinished(session: PlaybackSession, success: Boolean) {
        if (success) {
            complete(session, WakeGreetingPlayResult.CACHED_AUDIO)
        } else {
            onCachedFailure(session)
        }
    }

    private fun onCachedFailure(session: PlaybackSession) {
        val file = synchronized(lock) {
            if (active !== session || session.tier != Tier.CACHED_AUDIO) {
                return@synchronized null
            }
            session.tier = Tier.ANDROID_TTS
            session.cachedFile.also { session.cachedFile = null }
        } ?: return
        stopCachedEngine(session)
        val _ = runCatching { source.invalidate(file) }
        val _ = runCatching { source.prefetch(session.text) }
        startOfflineEngine(session)
    }

    private fun startOfflineEngine(session: PlaybackSession) {
        val engine = offlineEngineFactory()
        val accepted = synchronized(lock) {
            if (active !== session || session.tier != Tier.ANDROID_TTS || session.offlineEngine != null) {
                return@synchronized false
            }
            session.offlineEngine = engine
            true
        }
        if (!accepted) {
            engine.stop()
            return
        }
        armWatchdog(session, TTS_INITIALIZATION_TIMEOUT_MS) { fallback(session) }
        val started = runCatching {
            engine.start(
                session.text,
                onReady = { onOfflineReady(session) },
                onFinished = { success -> onOfflineFinished(session, success) },
            )
        }.getOrDefault(false)
        if (!started) onOfflineFinished(session, success = false)
        if (!isActive(session)) engine.stop()
    }

    private fun onOfflineReady(session: PlaybackSession) {
        val accepted = synchronized(lock) {
            if (active !== session || session.tier != Tier.ANDROID_TTS || session.offlineReady) {
                return@synchronized false
            }
            session.offlineReady = true
            true
        }
        if (accepted) armWatchdog(session, TTS_UTTERANCE_TIMEOUT_MS) { fallback(session) }
    }

    private fun onOfflineFinished(session: PlaybackSession, success: Boolean) {
        if (success) {
            complete(session, WakeGreetingPlayResult.ANDROID_TTS)
        } else {
            fallback(session)
        }
    }

    private fun armWatchdog(session: PlaybackSession, timeoutMs: Long, action: () -> Unit) {
        val job = scope.launch {
            delay(timeoutMs)
            action()
        }
        val previous = synchronized(lock) {
            if (active !== session) return@synchronized null
            session.watchdog.also { session.watchdog = job }
        }
        if (!isActive(session)) {
            job.cancel()
        } else {
            previous?.cancel()
        }
    }

    private fun complete(session: PlaybackSession, result: WakeGreetingPlayResult) {
        val completed = synchronized(lock) {
            if (active !== session) return@synchronized null
            active = null
            session
        } ?: return
        finalize(completed, result)
    }

    private fun fallback(session: PlaybackSession) {
        val completed = synchronized(lock) {
            if (active !== session) return@synchronized null
            active = null
            session.tier = Tier.FALLBACK_CUE
            session
        } ?: return
        finalize(completed, WakeGreetingPlayResult.FALLBACK_CUE, playFallbackCue = true)
    }

    private fun finalize(
        session: PlaybackSession,
        result: WakeGreetingPlayResult,
        playFallbackCue: Boolean = false,
    ) {
        if (!session.finished.compareAndSet(false, true)) return
        session.watchdog?.cancel()
        stopCachedEngine(session)
        stopOfflineEngine(session)
        val _ = runCatching { bargeIn.onPlaybackFinished(session.generation) }
        try {
            if (playFallbackCue) fallbackCue()
        } finally {
            session.onFinished(result)
        }
    }

    private fun stopCachedEngine(session: PlaybackSession) {
        val engine = synchronized(lock) {
            session.cachedEngine.also { session.cachedEngine = null }
        } ?: return
        val _ = runCatching { engine.stop() }
    }

    private fun stopOfflineEngine(session: PlaybackSession) {
        val engine = synchronized(lock) {
            session.offlineEngine.also { session.offlineEngine = null }
        } ?: return
        val _ = runCatching { engine.stop() }
    }

    private fun isActive(session: PlaybackSession): Boolean = synchronized(lock) { active === session }

    private enum class Tier {
        CACHED_AUDIO,
        ANDROID_TTS,
        FALLBACK_CUE,
    }

    private class PlaybackSession(
        val generation: Long,
        val text: String,
        val onFinished: (WakeGreetingPlayResult) -> Unit,
    ) {
        val finished = AtomicBoolean(false)
        var tier: Tier = Tier.CACHED_AUDIO
        var cachedFile: File? = null
        var cachedEngine: CachedGreetingEngine? = null
        var offlineEngine: OfflineGreetingEngine? = null
        var offlineReady = false
        var watchdog: Job? = null
    }
}
