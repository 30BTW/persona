package persona.core.contracts.api

import kotlinx.coroutines.flow.StateFlow

/**
 * Dictation the hub transcribes (`GET /api/v1/assistant/dictation`, docs/protocol/protocol.md "Dictation"). It never
 * touches the microphone: the page that dictates records, and sends what it recorded.
 */
interface HubDictation {
    /** The owner lets dictation go to the hub and the hub can transcribe now; false while offline or unknown. */
    val available: StateFlow<Boolean>

    /** One recording. Its audio may be sent at once: it is held until the hub is ready. [listener] is called on any thread. */
    fun open(listener: Listener): Stream

    interface Listener {
        /** The words of the sentence being said, so far; each call replaces the last. */
        fun interim(text: String)

        /** A finished sentence; it replaces the interim words. */
        fun sentence(text: String)

        /** Every word of a [Stream.finish]ed recording came. Nothing is called after it. */
        fun ended()

        /** The hub cannot transcribe the rest of this recording. Nothing is called after it. */
        fun failed()
    }

    interface Stream {
        /** Microphone audio in order: PCM16 little-endian, mono, [SAMPLE_RATE] Hz, whole samples. */
        fun send(pcm: ByteArray)

        /** The recording is over; the hub still owes its last words. */
        fun finish()

        /** Drops the recording and whatever the hub had yet to say. */
        fun cancel()
    }

    companion object {
        const val SAMPLE_RATE = 16_000
    }
}
