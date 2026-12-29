package persona.spacepro.voice

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

enum class VoiceCueKind {
    EARCON,
    SHORT_PROMPT,
}

data class VoiceCueSpec(
    val id: String,
    val kind: VoiceCueKind = VoiceCueKind.EARCON,
)

/** Stable IDs only. Actual localized audio assets stay in the host's audio/res layer. */
object VoiceCues {
    val LOCAL_CONFIRM = VoiceCueSpec("local_confirm")
    val HUB_CONFIRM = VoiceCueSpec("hub_confirm")
    val UNDO_AVAILABLE = VoiceCueSpec("undo_available")
    val CANCEL = VoiceCueSpec("cancel")
    val MICROPHONE_OCCUPIED = VoiceCueSpec("microphone_occupied")

    val NEXT_ITEM = shortPrompt("next_item")
    val PREVIOUS_ITEM = shortPrompt("previous_item")
    val ITEM_OPENED = shortPrompt("item_opened")
    val READ_ALOUD = shortPrompt("read_aloud")
    val STOPPED = shortPrompt("stopped")

    val HIGH_FREQUENCY: List<VoiceCueSpec> = listOf(
        LOCAL_CONFIRM,
        HUB_CONFIRM,
        UNDO_AVAILABLE,
        CANCEL,
        MICROPHONE_OCCUPIED,
        NEXT_ITEM,
        PREVIOUS_ITEM,
        ITEM_OPENED,
        READ_ALOUD,
        STOPPED,
    )

    fun shortPrompt(id: String): VoiceCueSpec =
        VoiceCueSpec(id = id, kind = VoiceCueKind.SHORT_PROMPT)
}

sealed interface VoiceCueState {
    data object Idle : VoiceCueState
    data object Ready : VoiceCueState
    data class Playing(val cueId: String, val generation: Long) : VoiceCueState
    data class Missed(val cueId: String, val reason: VoiceCueMissReason) : VoiceCueState
}

enum class VoiceCueMissReason {
    NOT_PRELOADED,
    PLAYBACK_FAILED,
}

data class VoiceCueResult(
    val accepted: Boolean,
    val cueId: String,
    val generation: Long = 0L,
    val feedbackLatencyMs: Long? = null,
    val missReason: VoiceCueMissReason? = null,
) {
    /** The D-plan ceiling for a local command, not a measured device result. */
    val withinLocalFeedbackBudget: Boolean?
        get() = feedbackLatencyMs?.let { it <= LOCAL_FEEDBACK_BUDGET_MS }

    companion object {
        const val LOCAL_TARGET_FEEDBACK_MS = 390L
        const val LOCAL_FEEDBACK_BUDGET_MS = 600L
    }
}

/** Host adapter: load before the command; play must be non-blocking on the feedback path. */
interface VoiceCueSink<H : Any> {
    fun play(cue: VoiceCueSpec, handle: H): Boolean
    fun stop() = Unit
}

/**
 * Cached earcon/short-prompt state machine.
 *
 * [loader] may decode a local effect or prepare a previously synthesized short sentence. It is
 * never invoked by [play]: a cache miss fails immediately and leaves the host free to choose a
 * streaming/TTS fallback. Stale playback completions cannot finish a newer generation.
 */
class VoiceCueCache<H : Any>(
    private val loader: (VoiceCueSpec) -> H?,
    private val sink: VoiceCueSink<H>,
    private val clock: () -> Long = { System.nanoTime() / NANOS_PER_MILLI },
) {
    private val lock = Any()
    private val handles = HashMap<String, H>()
    private val _state = MutableStateFlow<VoiceCueState>(VoiceCueState.Idle)
    val state: StateFlow<VoiceCueState> = _state.asStateFlow()

    private var generation = 0L
    private var lastLatencyMs: Long? = null

    fun preload(cues: Collection<VoiceCueSpec> = VoiceCues.HIGH_FREQUENCY): Set<String> {
        val loadedNow = LinkedHashSet<String>()
        for (cue in cues) {
            val alreadyLoaded = synchronized(lock) { handles.containsKey(cue.id) }
            if (alreadyLoaded) {
                loadedNow.add(cue.id)
                continue
            }
            val handle = runCatching { loader(cue) }.getOrNull() ?: continue
            synchronized(lock) {
                if (!handles.containsKey(cue.id)) handles[cue.id] = handle
                if (_state.value !is VoiceCueState.Playing) {
                    _state.value = VoiceCueState.Ready
                }
            }
            loadedNow.add(cue.id)
        }
        return loadedNow
    }

    fun preload(vararg cues: VoiceCueSpec): Set<String> = preload(cues.toList())

    fun loadedCueIds(): Set<String> = synchronized(lock) { handles.keys.toSet() }

    /**
     * [originAtMs] is the last relevant voice/command timestamp. When supplied, the result records
     * actual feedback latency; callers should report it separately from model execution latency.
     */
    fun play(
        cue: VoiceCueSpec,
        originAtMs: Long? = null,
        nowMs: Long = clock(),
    ): VoiceCueResult {
        val latency = originAtMs?.let { (nowMs - it).coerceAtLeast(0L) }
        val handle: H
        val playbackGeneration: Long
        synchronized(lock) {
            lastLatencyMs = latency
            val cached = handles[cue.id]
            if (cached == null) {
                _state.value = VoiceCueState.Missed(cue.id, VoiceCueMissReason.NOT_PRELOADED)
                return VoiceCueResult(
                    accepted = false,
                    cueId = cue.id,
                    feedbackLatencyMs = latency,
                    missReason = VoiceCueMissReason.NOT_PRELOADED,
                )
            }
            handle = cached
            generation += 1L
            playbackGeneration = generation
            _state.value = VoiceCueState.Playing(cue.id, playbackGeneration)
        }

        val played = runCatching { sink.play(cue, handle) }.getOrDefault(false)
        if (!played) {
            synchronized(lock) {
                if (_state.value is VoiceCueState.Playing &&
                    (_state.value as VoiceCueState.Playing).generation == playbackGeneration
                ) {
                    _state.value = VoiceCueState.Missed(cue.id, VoiceCueMissReason.PLAYBACK_FAILED)
                }
            }
            return VoiceCueResult(
                accepted = false,
                cueId = cue.id,
                generation = playbackGeneration,
                feedbackLatencyMs = latency,
                missReason = VoiceCueMissReason.PLAYBACK_FAILED,
            )
        }
        return VoiceCueResult(
            accepted = true,
            cueId = cue.id,
            generation = playbackGeneration,
            feedbackLatencyMs = latency,
        )
    }

    /** Ignores a completion from an older cue or from playback that was already stopped. */
    fun onPlaybackFinished(playbackGeneration: Long) = synchronized(lock) {
        val playing = _state.value as? VoiceCueState.Playing ?: return@synchronized
        if (playing.generation != playbackGeneration) return@synchronized
        _state.value = if (handles.isEmpty()) VoiceCueState.Idle else VoiceCueState.Ready
    }

    fun stopPlayback() {
        synchronized(lock) {
            generation += 1L
            _state.value = if (handles.isEmpty()) VoiceCueState.Idle else VoiceCueState.Ready
        }
        val _ = runCatching { sink.stop() }
    }

    fun release() {
        synchronized(lock) {
            generation += 1L
            handles.clear()
            _state.value = VoiceCueState.Idle
        }
        val _ = runCatching { sink.stop() }
    }

    fun lastFeedbackLatencyMs(): Long? = synchronized(lock) { lastLatencyMs }

    private companion object {
        const val NANOS_PER_MILLI = 1_000_000L
    }
}
