package persona.core.hub

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import okio.Buffer
import persona.core.contracts.api.HubDictation

/**
 * One recording on its way to the hub's dictation socket. It holds the audio until the hub says `ready`, sends it a
 * tenth of a second at a time, and moves a recording longer than the hub's five minutes to a new session without
 * losing what is said in between.
 */
internal class HubDictationPump(
    private val scope: CoroutineScope,
    private val listener: HubDictation.Listener,
    /** The way to the hub now; null when there is none. */
    private val config: () -> HubDictationConfig?,
    private val readyMillis: Long = READY_MILLIS,
    private val sessionBytes: Long = SESSION_BYTES,
) : HubDictation.Stream {
    private val lock = Any()
    private val pending = Buffer()
    private var session: HubDictationSession? = null
    private var readyTimeout: Job? = null
    /** Which session is current: callbacks of the ones before it are dropped. */
    private var turn = 0
    private var sent = 0L
    private var ready = false
    /** The current session was told to stop because it is full; the next one takes over once its last words came. */
    private var full = false
    private var finishing = false
    private var over = false

    fun start() {
        val config = config()
        val own: Int
        val next: HubDictationSession?
        synchronized(lock) {
            if (over) return
            own = ++turn
            ready = false
            full = false
            sent = 0
            next = config?.let { session(it, own) }
            session = next
            readyTimeout = scope.launch {
                delay(readyMillis)
                fail(own)
            }
        }
        if (next?.start() != true) fail(own)
    }

    // No language: a sentence that mixes languages stays as it was said, like the iPhone's.
    private fun session(config: HubDictationConfig, own: Int) = HubDictationSession(
        config, languageTag = "",
        onReady = { ready(own) },
        onInterim = { if (isCurrent(own)) listener.interim(it.trim()) },
        onSentence = { if (isCurrent(own)) listener.sentence(it.trim()) },
        onDone = { done(own) },
        onUnavailable = { code ->
            // OkHttp does not retry an upgrade on a pooled connection that died behind a forwarder, so the next recording
            // would fail the same way (docs/android/android.md).
            if (code == HubDictationSession.TRANSPORT_ERROR) config.httpClient.connectionPool.evictAll()
            fail(own)
        },
    )

    private fun isCurrent(own: Int) = synchronized(lock) { !over && own == turn }

    override fun send(pcm: ByteArray) {
        val own = synchronized(lock) {
            if (over || finishing) return
            pending.write(pcm)
            flush()
            if (pending.size <= MAX_PENDING_BYTES) return
            turn
        }
        fail(own)
    }

    override fun finish() = synchronized(lock) {
        if (over || finishing) return
        finishing = true
        flush()
    }

    override fun cancel() {
        val _ = close()
    }

    private fun ready(own: Int) = synchronized(lock) {
        if (over || own != turn) return
        readyTimeout?.cancel()
        ready = true
        flush()
    }

    /** Sends what is due; call with [lock] held. The hub drops a client that is 16 frames ahead, so a backlog goes in large ones. */
    private fun flush() {
        val session = session ?: return
        if (!ready || full) return
        while (pending.size >= FRAME_BYTES || (finishing && pending.size > 0)) {
            val frame = pending.readByteArray(minOf(pending.size, MAX_SENT_FRAME_BYTES))
            val _ = session.sendPcm(frame, frame.size)
            sent += frame.size
            if (sent >= sessionBytes) {
                full = true
                session.stop()
                return
            }
        }
        if (finishing) session.stop()
    }

    private fun done(own: Int) {
        val next = synchronized(lock) {
            if (over || own != turn) return
            full && !(finishing && pending.size == 0L)
        }
        if (next) return start()
        val asked = synchronized(lock) { finishing }
        if (close()) if (asked) listener.ended() else listener.failed()
    }

    private fun fail(own: Int) {
        if (isCurrent(own) && close()) listener.failed()
    }

    /** False when it was over already. */
    private fun close(): Boolean {
        val last = synchronized(lock) {
            if (over) return false
            over = true
            readyTimeout?.cancel()
            pending.clear()
            session.also { session = null }
        }
        last?.cancel()
        return true
    }

    internal companion object {
        const val READY_MILLIS = 5_000L
        const val BYTES_PER_SECOND = HubDictation.SAMPLE_RATE * 2L
        /** A tenth of a second. */
        const val FRAME_BYTES = BYTES_PER_SECOND / 10
        /** Two seconds, under the hub's 64 KiB. */
        const val MAX_SENT_FRAME_BYTES = BYTES_PER_SECOND * 2
        /** The longest the hub may take to finish one session and be ready for the next. */
        const val MAX_PENDING_BYTES = BYTES_PER_SECOND * 20
        /** The hub ends a session five minutes after it opened, its start included. */
        const val SESSION_BYTES = BYTES_PER_SECOND * (4 * 60 + 40)
    }
}
