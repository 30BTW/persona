package persona.spacepro.state

import android.util.Log
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.spacepro.voice.ResidentWakeDevice
import persona.spacepro.voice.WakeWordLoopEvents
import persona.spacepro.voice.greeting.WakeGreetingPlayResult
import persona.spacepro.voice.greeting.WakeVoiceConfig
import persona.spacepro.voice.greeting.sanitizeWakeGreetingText
import persona.spacepro.voice.kws.WakePhraseCheck
import persona.spacepro.voice.kws.WakePhraseProblem
import persona.spacepro.voice.kws.WakeWordLoop
import persona.spacepro.voice.kws.check

/** Why hands-free wake is on but not listening, when that is not simply because the person is speaking. */
internal enum class WakeBlock { NotPresent, NoPermission, MicrophoneInUse, Failed }

/**
 * Decides when the wake-word loop may record, and owns the engine behind it.
 *
 * The loop is never paused and resumed by hand from many places. Callers report facts ([update]) and [applyLocked]
 * derives one answer, so a missed or repeated report cannot leave the microphone taken or the wake word deaf.
 *
 * Every retry follows an event the person can see: a setting changed, the headset was put on again, another app released
 * the microphone, or the retry button. Nothing here retries on a timer.
 */
internal class SpatialResidentWakeController(
    private val scope: CoroutineScope,
    private val publish: ((SpatialResidentState) -> SpatialResidentState) -> Unit,
    /** Runs on [scope]. The caller must answer with [hitHandled]; the wake word stays paused until then. */
    private val onWake: () -> Unit,
) {
    private val lock = Any()

    @Volatile
    private var device: ResidentWakeDevice? = null

    @Volatile
    var config: WakeVoiceConfig = WakeVoiceConfig(wakeWordEnabled = false)
        private set
    private var loop: WakeWordLoop? = null
    private var loading = false

    /** Identifies the engine in use; events of a replaced one are ignored. */
    @Volatile
    private var engine = 0L

    /** Read by the capture thread for every buffer. */
    @Volatile
    private var wanted = false
    private var present = false
    private var capturing = false
    private var hitPending = false
    private var previews = 0
    private var leased = false
    private var microphoneFree = true
    private var silenced = false
    private var retrySilence = false
    private var failed = false

    /** The wake recorder's own audio session while it is open. */
    val audioSessionId: Int? get() = synchronized(lock) { loop }?.audioSessionId

    fun attach(next: ResidentWakeDevice) {
        synchronized(lock) {
            device = next
            config = next.preferences.load()
            applyLocked()
        }
        next.microphone.watch(::recheck)
    }

    /**
     * [isPresent]: the headset is worn and the side anchor is visible. [isCapturing]: Persona itself is recording or
     * recognizing speech for someone, by hold, orb, dictation or an earlier wake.
     */
    fun update(isPresent: Boolean, isCapturing: Boolean) = synchronized(lock) {
        if (isPresent && !present) {
            // Losing the window also silences the recorder. Coming back is a new attempt, not a reconnect loop.
            retrySilence = silenced
            failed = false
        }
        if (capturing && !isCapturing) failed = false
        present = isPresent
        capturing = isCapturing
        applyLocked()
    }

    fun hitHandled(isPresent: Boolean, isCapturing: Boolean) = synchronized(lock) {
        hitPending = false
        update(isPresent, isCapturing)
    }

    fun recheck() = synchronized(lock) { applyLocked() }

    /** The person saw why listening stopped and asks for another try. */
    fun retry() = synchronized(lock) {
        retrySilence = silenced
        failed = false
        applyLocked()
    }

    private fun applyLocked() {
        val device = device ?: return
        val current = loop
        val free = device.microphone.isFree(current?.audioSessionId)
        if (free && !microphoneFree) failed = false
        microphoneFree = free
        val block = when {
            !present -> WakeBlock.NotPresent
            !device.microphone.isPermitted() -> WakeBlock.NoPermission
            !free -> WakeBlock.MicrophoneInUse
            failed -> WakeBlock.Failed
            else -> null
        }
        wanted = config.wakeWordEnabled && block == null
        val busy = hitPending || capturing || previews > 0
        when {
            !config.wakeWordEnabled -> unloadLocked()
            current == null -> if (wanted && !loading) loadLocked()
            else -> driveLocked(current, busy)
        }
        publish {
            it.copy(wakeConfig = config, wakeSilenced = silenced, wakeBlock = block.takeUnless { busy })
        }
    }

    /** Takes the lease before any start and returns it after, so no order of events opens a second recorder. */
    private fun driveLocked(current: WakeWordLoop, busy: Boolean) {
        if (busy && !leased) {
            leased = true
            current.pauseForActiveCapture()
        }
        when {
            !wanted -> current.stop()
            !silenced -> {
                val _ = current.start()
            }
            retrySilence && !busy -> {
                silenced = false
                retrySilence = false
                val _ = current.retryAfterSilence()
            }
        }
        if (!busy && leased) {
            leased = false
            current.resumeAfterActiveCapture()
        }
    }

    // ---- Engine ----

    private fun loadLocked() {
        val device = device ?: return
        val phrase = config.wakePhrase
        val id = ++engine
        loading = true
        val _ = scope.launch {
            val created = createLoop(device, phrase, id)
            val stale = synchronized(lock) {
                if (id != engine) {
                    created
                } else {
                    loading = false
                    loop = created
                    failed = created == null
                    applyLocked()
                    null
                }
            }
            stale?.close()
        }
    }

    /** A phrase the engine refuses falls back to the bundled phrases, so the headset still answers to its default name. */
    private suspend fun createLoop(device: ResidentWakeDevice, phrase: String, id: Long): WakeWordLoop? {
        val keywords = (check(phrase) as? WakePhraseCheck.Accepted)?.keywordsText
        for (attempt in listOfNotNull(keywords) + null) {
            try {
                return device.createLoop(attempt, eventsFor(id))
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: Throwable) {
                // Includes a missing or incompatible native library, which is an Error rather than an Exception.
                logW("wake_engine_failed custom=${attempt != null} error=${failure.javaClass.simpleName}")
            }
        }
        return null
    }

    private fun eventsFor(id: Long) = WakeWordLoopEvents(
        canListen = { wanted && id == engine },
        onWake = { onHit(id) },
        onSilenced = {
            synchronized(lock) {
                if (id == engine) {
                    silenced = true
                    retrySilence = false
                    applyLocked()
                }
            }
        },
        onError = { message ->
            logW("wake_capture_failed $message")
            synchronized(lock) {
                if (id == engine) {
                    failed = true
                    applyLocked()
                }
            }
        },
        onListeningChanged = { listening ->
            synchronized(lock) {
                if (id == engine) publish { it.copy(wakeListening = listening) }
            }
        },
    )

    /** On the capture thread: gives up the microphone before anything else happens. */
    private fun onHit(id: Long) {
        synchronized(lock) {
            if (id != engine || !wanted || leased || hitPending) return
            hitPending = true
            applyLocked()
        }
        val _ = scope.launch { onWake() }
    }

    private fun unloadLocked() {
        engine += 1L
        loading = false
        loop?.close()
        loop = null
        leased = false
        silenced = false
        retrySilence = false
        failed = false
        publish { it.copy(wakeListening = false) }
    }

    // ---- Settings ----

    fun setEnabled(enabled: Boolean) = change { it.copy(wakeWordEnabled = enabled) }

    /** Turning the greeting on without any text brings the default words back. */
    fun setGreetingEnabled(enabled: Boolean) {
        change {
            it.copy(
                greetingEnabled = enabled,
                greetingText = if (enabled) it.greetingText.ifBlank { WakeVoiceConfig().greetingText } else it.greetingText,
            )
        }
        prefetchGreeting()
    }

    fun check(phrase: String): WakePhraseCheck =
        device?.compiler?.check(phrase) ?: WakePhraseCheck.Rejected(WakePhraseProblem.Invalid)

    /** Saves an accepted phrase and reloads the engine with it; a rejected one changes nothing. */
    fun savePhrase(phrase: String): WakePhraseCheck = check(phrase).also { checked ->
        if (checked is WakePhraseCheck.Accepted) {
            synchronized(lock) {
                val current = device ?: return@synchronized
                config = current.preferences.save(config.copy(wakePhrase = checked.phrase))
                unloadLocked()
                applyLocked()
            }
        }
    }

    /** Returns false for blank text, which the switch is for. */
    fun saveGreeting(text: String): Boolean {
        val clean = sanitizeWakeGreetingText(text)
        if (clean.isEmpty()) return false
        change { it.copy(greetingText = clean) }
        prefetchGreeting()
        return true
    }

    private fun change(edit: (WakeVoiceConfig) -> WakeVoiceConfig) = synchronized(lock) {
        val current = device ?: return@synchronized
        config = current.preferences.save(edit(config))
        applyLocked()
    }

    // ---- Greeting ----

    /** Fetches the greeting's clip ahead of time, so answering never waits for the network. */
    fun prefetchGreeting() {
        val current = config
        if (current.greetingEnabled) device?.greetingSource?.prefetch(current.greetingText)
    }

    /** Speaks the greeting, or skips it when it is off. [onFinished] gets null when nothing was played. */
    fun greet(onFinished: (WakeGreetingPlayResult?) -> Unit) {
        val current = config
        val player = device?.greeting
        if (player == null || !current.greetingEnabled || current.greetingText.isBlank()) {
            onFinished(null)
        } else {
            player.playGreeting(current.greetingText, onFinished)
        }
    }

    /** Wake listening pauses meanwhile, since a greeting may contain the wake phrase itself. */
    fun previewGreeting(text: String) {
        val player = device?.greeting ?: return
        val clean = sanitizeWakeGreetingText(text)
        if (clean.isEmpty()) return
        synchronized(lock) {
            if (hitPending || capturing) return
            previews += 1
            applyLocked()
        }
        player.previewGreeting(clean) {
            synchronized(lock) {
                previews -= 1
                applyLocked()
            }
        }
    }

    fun stopGreeting() {
        device?.greeting?.stop()
    }

    private fun logW(message: String) {
        val _ = runCatching { Log.w(TAG, message) }
    }

    private companion object {
        const val TAG = "PersonaResident"
    }
}
