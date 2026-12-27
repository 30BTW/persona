package persona.core.hub

import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.serialization.json.jsonObject
import okhttp3.OkHttpClient
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okio.ByteString
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.HubDictation

class HubDictationTest {
    /** One session as the hub sees it; the test answers it. */
    private class HubSide : WebSocketListener() {
        lateinit var socket: WebSocket
        val frames = LinkedBlockingQueue<Any>()
        override fun onOpen(webSocket: WebSocket, response: Response) { socket = webSocket }
        override fun onMessage(webSocket: WebSocket, text: String) { frames.add(text) }
        override fun onMessage(webSocket: WebSocket, bytes: ByteString) { frames.add(bytes) }
        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) { webSocket.close(1000, null) }
        fun next(): Any = checkNotNull(frames.poll(5, TimeUnit.SECONDS)) { "No frame came" }
        fun say(json: String) { assertTrue(socket.send(json)) }
        /** The audio up to the next text frame, which is returned with it. */
        fun audioUntilText(): Pair<ByteArray, String> {
            var audio = ByteArray(0)
            while (true) when (val frame = next()) {
                is ByteString -> audio += frame.toByteArray()
                else -> return audio to frame as String
            }
        }
    }

    private class Heard : HubDictation.Listener {
        val calls = LinkedBlockingQueue<String>()
        override fun interim(text: String) { calls.add("interim $text") }
        override fun sentence(text: String) { calls.add("sentence $text") }
        override fun ended() { calls.add("ended") }
        override fun failed() { calls.add("failed") }
        fun next(): String? = calls.poll(5, TimeUnit.SECONDS)
    }

    private val server = MockWebServer()
    private val http = OkHttpClient()
    private val scope = CoroutineScope(Dispatchers.Default + Job())
    private val heard = Heard()

    @After fun close() {
        scope.cancel()
        http.dispatcher.cancelAll()
        http.dispatcher.executorService.shutdown()
        val _ = runCatching { server.shutdown() }
    }

    private fun session() = HubSide().also { server.enqueue(MockResponse().withWebSocketUpgrade(it)) }

    private fun pump(readyMillis: Long = 5_000, sessionBytes: Long = HubDictationPump.SESSION_BYTES) = HubDictationPump(
        scope, heard, { HubDictationConfig(server.url("/").toString(), "test-token", http) }, readyMillis, sessionBytes,
    ).also { it.start() }

    private fun audio(size: Int, from: Int = 0) = ByteArray(size) { (it + from).toByte() }

    @Test fun holdsAudioUntilReadyAndDeliversTheLastWordsAfterFinish() {
        val hub = session()
        val stream = pump()
        val spoken = audio(5_002)
        stream.send(spoken)
        assertEquals("""{"type":"start"}""", hub.next())
        assertNull("Audio was sent before ready", hub.frames.poll(100, TimeUnit.MILLISECONDS))
        stream.finish()
        hub.say("""{"type":"ready"}""")
        val (received, control) = hub.audioUntilText()
        assertArrayEquals(spoken, received)
        assertEquals("""{"type":"stop"}""", control)
        hub.say("""{"type":"interim","text":"hel"}""")
        hub.say("""{"type":"sentence","text":" hello "}""")
        hub.say("""{"type":"done"}""")
        assertEquals(listOf("interim hel", "sentence hello", "ended"), List(3) { heard.next() })
        val request = server.takeRequest()
        assertEquals("/api/v1/assistant/dictation", request.path)
        assertEquals("Bearer test-token", request.getHeader("Authorization"))
    }

    @Test fun aLongBacklogGoesInFewFramesTheHubAccepts() {
        val hub = session()
        val stream = pump()
        val spoken = audio(HubDictationPump.MAX_PENDING_BYTES.toInt())
        stream.send(spoken)
        hub.next()
        stream.finish()
        hub.say("""{"type":"ready"}""")
        val frames = generateSequence { hub.next() }.takeWhile { it is ByteString }.map { (it as ByteString).size }.toList()
        assertEquals(spoken.size, frames.sum())
        assertTrue("$frames", frames.size <= 16 && frames.all { it <= 64 * 1024 && it % 2 == 0 })
    }

    @Test fun aFullSessionHandsOverToANewOneWithoutLosingAudio() {
        val first = session()
        val second = session()
        val stream = pump(sessionBytes = 6_400)
        first.next(); first.say("""{"type":"ready"}""")
        stream.send(audio(6_400))
        val (before, stop) = first.audioUntilText()
        assertEquals("""{"type":"stop"}""", stop)
        stream.send(audio(3_200, from = 7))
        first.say("""{"type":"sentence","text":"one"}""")
        first.say("""{"type":"done"}""")
        assertEquals("""{"type":"start"}""", second.next())
        stream.finish()
        second.say("""{"type":"ready"}""")
        val (after, _) = second.audioUntilText()
        assertArrayEquals(audio(6_400), before)
        assertArrayEquals(audio(3_200, from = 7), after)
        second.say("""{"type":"sentence","text":"two"}""")
        second.say("""{"type":"done"}""")
        assertEquals(listOf("sentence one", "sentence two", "ended"), List(3) { heard.next() })
    }

    @Test fun refusalErrorSilenceAndAnUnaskedEndAllFailOnce() {
        server.enqueue(MockResponse().setResponseCode(429))
        pump()
        assertEquals("failed", heard.next())

        val broken = session()
        pump()
        broken.next(); broken.say("""{"type":"error","code":"no_upstream"}""")
        assertEquals("failed", heard.next())

        session()
        pump(readyMillis = 50)
        assertEquals("failed", heard.next())

        val ended = session()
        pump()
        ended.next(); ended.say("""{"type":"ready"}"""); ended.say("""{"type":"done"}""")
        assertEquals("failed", heard.next())
        assertNull(heard.calls.poll(100, TimeUnit.MILLISECONDS))
    }

    @Test fun cancelTellsTheHubAndSilencesIt() {
        val hub = session()
        val stream = pump()
        hub.next(); hub.say("""{"type":"ready"}""")
        stream.send(audio(3_200))
        assertTrue(hub.next() is ByteString)
        stream.cancel()
        assertEquals("""{"type":"cancel"}""", hub.next())
        hub.socket.send("""{"type":"sentence","text":"late"}""")
        assertNull(heard.calls.poll(100, TimeUnit.MILLISECONDS))
    }

    @Test fun onlyAReadyHubThatMayTranscribeIsUsed() {
        fun available(json: String) = hubDictationAvailable(JsonCodec.parseToJsonElement(json).jsonObject)
        fun settings(mode: String, ready: Boolean) =
            available("""{"dictation_transcription_mode":"$mode","dictation_transcription_ready":$ready}""")
        assertTrue(settings("auto", true)); assertTrue(settings("hub", true))
        assertFalse(settings("device", true)); assertFalse(settings("auto", false)); assertFalse(settings("hub", false))
        assertFalse(settings("future", true)); assertFalse(available("{}")); assertFalse(hubDictationAvailable(null))
    }

    @Test fun samplesAreLittleEndian() {
        val bytes = ByteArray(6)
        HubDictationProtocol.encodePcm16(shortArrayOf(1, -2, Short.MIN_VALUE, 9), 3, bytes)
        assertArrayEquals(byteArrayOf(1, 0, -2, -1, 0, -128), bytes)
    }
}
