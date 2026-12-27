package persona.feature.chat

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.api.HubDictation

/** The hub when it can transcribe, else the phone's recognizer; throws when there is neither. */
internal fun openDictation(
    hub: HubDictation?,
    microphone: () -> DictationMicrophone,
    scope: CoroutineScope,
    listener: DictationSession.Listener,
    phone: ((DictationSession.Listener) -> DictationSession.Input)?,
): DictationSession.Input = when {
    hub != null -> HubDictationInput(hub, microphone(), scope, listener, phone)
    phone != null -> phone(listener)
    else -> throw IllegalStateException("No dictation")
}

/**
 * A recording the hub transcribes while it runs. When the hub (or the microphone) fails, the words so far stay and the
 * phone's recognizer takes over the rest; Android gives the microphone to one of them at a time, so they cannot run side
 * by side as on the iPhone. Lives on [scope]'s thread, the main one.
 */
internal class HubDictationInput(
    private val hub: HubDictation,
    private val microphone: DictationMicrophone,
    private val scope: CoroutineScope,
    private val listener: DictationSession.Listener,
    private val phone: ((DictationSession.Listener) -> DictationSession.Input)?,
) : DictationSession.Input {
    private var stream: HubDictation.Stream? = null
    private var fallback: DictationSession.Input? = null
    private var recording = false
    private var stopping = false
    /** The hub's part is over; the phone takes the rest once the microphone is free. */
    private var over = false
    private var closed = false
    private var sentences = ""
    private var interim = ""
    private val words get() = withDictation(sentences, interim)

    override val remote get() = fallback == null

    override fun start() {
        fallback?.let { return it.start() }
        if (closed || stream != null) return
        val opened = hub.open(object : HubDictation.Listener {
            override fun interim(text: String) = onMain { interim = text; listener.partial(words) }
            override fun sentence(text: String) = onMain {
                sentences = withDictation(sentences, text)
                interim = ""
                listener.partial(words)
            }
            override fun ended() = onMain { over = true; listener.result(words) }
            override fun failed() = onMain { fail() }
        })
        stream = opened
        recording = true
        microphone.start(onAudio = opened::send, onEnd = { broken ->
            // After the last audio, on the microphone's thread: nothing said before the stop is cut off.
            if (!broken) opened.finish()
            onMain(evenOver = true) {
                recording = false
                if (over) takeOver() else if (broken) fail()
            }
        })
    }

    override fun stop() {
        fallback?.let { return it.stop() }
        stopping = true
        microphone.stop()
    }

    override fun close() {
        closed = true
        microphone.stop()
        stream?.cancel()
        fallback?.close()
    }

    private fun onMain(evenOver: Boolean = false, action: () -> Unit) {
        val _ = scope.launch { if (!closed && (evenOver || !over)) action() }
    }

    private fun fail() {
        over = true
        stream?.cancel()
        if (recording) microphone.stop() else takeOver()
    }

    private fun takeOver() {
        val open = phone
        if (stopping || open == null) return giveUp()
        val said = words
        try {
            val next = open(listener)
            fallback = next
            // The session keeps a finished phrase and starts the next one, which is the phone's.
            if (said.isBlank()) next.start() else listener.result(said)
        } catch (_: RuntimeException) {
            listener.failed(false)
        }
    }

    /** The recording broke off for good. What was heard before a stop is the result; anything else is a failure. */
    private fun giveUp() {
        if (stopping && words.isNotBlank()) listener.result(words) else listener.failed(false)
    }
}
