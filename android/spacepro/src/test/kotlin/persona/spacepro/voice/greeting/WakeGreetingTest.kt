package persona.spacepro.voice.greeting

import com.sun.net.httpserver.HttpExchange
import com.sun.net.httpserver.HttpServer
import java.io.File
import java.net.InetAddress
import java.net.InetSocketAddress
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.nio.file.Files
import java.security.MessageDigest
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import okhttp3.OkHttpClient
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.voice.BargeInController
import persona.spacepro.voice.BargeInMode

@OptIn(ExperimentalCoroutinesApi::class)
class WakeGreetingTest {
    @Test
    fun defaultsAndSanitizerKeepSpokenTextBounded() {
        assertTrue(WakeVoiceConfig().wakeWordEnabled)
        assertTrue(WakeVoiceConfig().greetingEnabled)
        assertEquals("小派小派", WakeVoiceConfig().wakePhrase) // i18n-ignore: wake fixture
        assertEquals("我在，请讲", WakeVoiceConfig().greetingText) // i18n-ignore: greeting fixture
        assertEquals("我在，请讲", sanitizeWakeGreetingText(" \n我\u0000在，\t请讲\r\n "))
        assertEquals("", sanitizeWakeGreetingText(" \n\t\r "))
        assertEquals(MAX_WAKE_GREETING_CHARS, sanitizeWakeGreetingText("a".repeat(80)).length)
        val emoji = sanitizeWakeGreetingText("😀".repeat(30))
        assertTrue(emoji.length <= MAX_WAKE_GREETING_CHARS)
        assertFalse(emoji.lastOrNull()?.let(Character::isHighSurrogate) == true)
    }

    @Test
    fun preferencesNormalizePersistAndDisableBlankGreeting() {
        val store = InMemoryWakeVoicePreferenceStore()
        val preferences = WakeVoicePreferences(store)
        val saved = preferences.save(
            WakeVoiceConfig(
                wakeWordEnabled = false,
                wakePhrase = " 小派\n小派\u0000 ",
                greetingEnabled = true,
                greetingText = " 你好\n ",
            ),
        )

        assertEquals("小派小派", saved.wakePhrase) // i18n-ignore: wake fixture
        assertEquals("你好", saved.greetingText) // i18n-ignore: greeting fixture
        assertFalse(saved.wakeWordEnabled)
        assertEquals(saved, preferences.load())

        val disabled = preferences.save(saved.copy(greetingText = " \n\t", greetingEnabled = true))
        assertFalse(disabled.greetingEnabled)
        assertEquals("", disabled.greetingText)
        assertEquals(disabled, preferences.load())
        assertEquals(
            WakeVoiceConfig().wakePhrase,
            preferences.save(disabled.copy(wakePhrase = " \n")).wakePhrase,
        )
    }

    @Test
    fun cacheUsesSpecifiedSha256KeyAndPrunesOldestBeyondFive() = withTempDirectory { directory ->
        var now = 1_000L
        val cache = WakeGreetingCache(directory) { now }
        val text = "hello"
        val expectedKey = sha256("$HUB_BASE|$VOLC_ROUTE|$text")
        assertEquals("$expectedKey.audio", cache.fileFor(HUB_BASE, VOLC_ROUTE, text).name)
        assertNotEquals(
            cache.fileFor(HUB_BASE, VOLC_ROUTE, text),
            cache.fileFor(HUB_BASE, VOICE_ROUTE, text),
        )

        repeat(6) { index ->
            now += 1L
            assertNotNull(cache.store(HUB_BASE, VOLC_ROUTE, "text-$index", byteArrayOf(index.toByte(), 0)))
        }
        val files = directory.listFiles().orEmpty().filter { it.name.endsWith(".audio") }
        assertEquals(MAX_WAKE_GREETING_CACHE_FILES, files.size)
        assertNull(cache.find(HUB_BASE, VOLC_ROUTE, "text-0"))
        assertNotNull(cache.find(HUB_BASE, VOLC_ROUTE, "text-5"))
        assertTrue(directory.listFiles().orEmpty().none { it.name.endsWith(".tmp") })
    }

    @Test
    fun cacheTreatsEmptyFileAsMissAndInvalidatesOnlyItsOwnEntry() = withTempDirectory { directory ->
        val cache = WakeGreetingCache(directory)
        val file = cache.fileFor(HUB_BASE, VOLC_ROUTE, "empty")
        file.writeBytes(ByteArray(0))
        assertNull(cache.find(HUB_BASE, VOLC_ROUTE, "empty"))
        assertFalse(file.exists())

        val stored = cache.store(HUB_BASE, VOLC_ROUTE, "valid", byteArrayOf(1, 0))
        assertNotNull(stored)
        cache.invalidate(requireNotNull(stored))
        assertFalse(stored.exists())
    }

    @Test
    fun hubSynthesizerWrapsPcmAsWavAndReusesCache() = withTempDirectory { directory ->
        val hub = StubHub()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            hub.respond(VOLC_ROUTE, StubResponse(body = byteArrayOf(1, 0, 2, 0, 3, 0)))
            val cache = WakeGreetingCache(directory)
            val synthesizer = HubGreetingSynthesizer(
                hub.baseUrl,
                "test-token",
                OkHttpClient(),
                cache,
                scope,
            )
            val text = "我在，请讲" // i18n-ignore: Hub request fixture
            val file = synthesizer.synthesizeNow(text)
            assertNotNull(file)
            val bytes = requireNotNull(file).readBytes()
            assertEquals("RIFF", bytes.copyOfRange(0, 4).decodeToString())
            assertEquals("WAVE", bytes.copyOfRange(8, 12).decodeToString())
            assertEquals(44 + 6, bytes.size)
            assertEquals(24_000, ByteBuffer.wrap(bytes).order(ByteOrder.LITTLE_ENDIAN).getInt(24))
            assertArrayEquals(byteArrayOf(1, 0, 2, 0, 3, 0), bytes.copyOfRange(44, bytes.size))

            assertEquals(file, synthesizer.synthesizeNow(text))
            assertEquals(1, hub.requests.size)
            val request = hub.requests.single()
            assertEquals("POST", request.method)
            assertEquals("Bearer test-token", request.authorization)
            assertTrue(request.body.contains("\"text\":\"我在，请讲\""))
            assertTrue(request.body.contains("\"lang\":\"zh-CN\""))

            assertNotEquals(file, synthesizer.synthesizeNow("another phrase"))
            assertEquals(2, hub.requests.size)
        } finally {
            scope.cancel()
            hub.close()
        }
    }

    @Test
    fun hubSynthesizerQuietlyProbesSecondRouteOn404() = withTempDirectory { directory ->
        val hub = StubHub()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            hub.respond(VOLC_ROUTE, StubResponse(status = 404, contentType = "application/json"))
            hub.respond(VOICE_ROUTE, StubResponse(body = byteArrayOf(4, 0)))
            val cache = WakeGreetingCache(directory)
            val synthesizer = HubGreetingSynthesizer(
                hub.baseUrl,
                "test-token",
                OkHttpClient(),
                cache,
                scope,
            )

            val file = synthesizer.synthesizeNow("hello")
            assertEquals(cache.fileFor(hub.baseUrl, VOICE_ROUTE, "hello"), file)
            assertEquals(listOf(VOLC_ROUTE, VOICE_ROUTE), hub.requests.map { it.path })
        } finally {
            scope.cancel()
            hub.close()
        }
    }

    @Test
    fun hubSynthesizerDoesNotCacheUnavailableOrOversizedResponses() = withTempDirectory { directory ->
        val hub = StubHub()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            hub.respond(VOLC_ROUTE, StubResponse(status = 503, contentType = "application/json"))
            hub.respond(VOICE_ROUTE, StubResponse(status = 503, contentType = "application/json"))
            val cache = WakeGreetingCache(directory)
            val synthesizer = HubGreetingSynthesizer(
                hub.baseUrl,
                "test-token",
                OkHttpClient(),
                cache,
                scope,
            )
            assertNull(synthesizer.synthesizeNow("unavailable"))
            assertEquals(2, hub.requests.size)
            assertTrue(directory.listFiles().orEmpty().none { it.name.endsWith(".audio") })

            hub.respond(VOLC_ROUTE, StubResponse(body = ByteArray(MAX_HUB_GREETING_AUDIO_BYTES + 1)))
            assertNull(synthesizer.synthesizeNow("too large"))
            assertNull(cache.find(hub.baseUrl, VOLC_ROUTE, "too large"))
        } finally {
            scope.cancel()
            hub.close()
        }
    }

    @Test
    fun bargeInAdapterUsesGestureOnlyAndFinishesSameGeneration() {
        val controller = BargeInController()
        val adapter = ControllerWakeGreetingBargeIn(controller)
        adapter.startPlayback(-9L)
        assertEquals(BargeInMode.GESTURE_ONLY, controller.state.value)
        assertEquals(-9L, controller.currentPlaybackGeneration())
        adapter.onPlaybackFinished(-9L)
        assertEquals(BargeInMode.IDLE, controller.state.value)
    }

    @Test
    fun tier1CacheHitCompletesOnceAndFinishesBargeIn() = runTest {
        withTempDirectory { directory ->
            val file = File(directory, "cached.audio").apply { writeBytes(byteArrayOf(1, 0)) }
            val fixture = PlayerFixture(this@runTest, file)
            fixture.play()
            val engine = fixture.cachedEngines.single()
            assertEquals(1, engine.startCount)
            assertEquals(1, fixture.bargeIn.started.size)

            engine.finish(true)
            engine.finish(true)
            fixture.player.stop()
            assertEquals(listOf(WakeGreetingPlayResult.CACHED_AUDIO), fixture.results)
            assertEquals(fixture.bargeIn.started, fixture.bargeIn.finished)
            assertEquals(0, fixture.fallbackCount)
            assertTrue(fixture.offlineEngines.isEmpty())
        }
    }

    @Test
    fun cacheFailureInvalidatesThenFallsThroughTtsToCue() = runTest {
        withTempDirectory { directory ->
            val file = File(directory, "broken.audio").apply { writeBytes(byteArrayOf(1)) }
            val fixture = PlayerFixture(this@runTest, file)
            fixture.play()
            val cached = fixture.cachedEngines.single()
            cached.finish(false)
            cached.finish(false)

            assertEquals(listOf(file), fixture.source.invalidated)
            assertEquals(listOf("hello"), fixture.source.prefetched)
            val offline = fixture.offlineEngines.single()
            offline.finish(false)
            offline.finish(false)
            assertEquals(listOf(WakeGreetingPlayResult.FALLBACK_CUE), fixture.results)
            assertEquals(1, fixture.fallbackCount)
            assertEquals(1, cached.stopCount)
            assertEquals(1, offline.stopCount)
        }
    }

    @Test
    fun cacheMissUsesOfflineTtsAndPrefetchesForNextWake() = runTest {
        val fixture = PlayerFixture(this@runTest, cachedFile = null)
        fixture.play()
        assertEquals(listOf("hello"), fixture.source.prefetched)
        val offline = fixture.offlineEngines.single()
        offline.ready()
        offline.finish(true)
        offline.finish(true)

        assertEquals(listOf(WakeGreetingPlayResult.ANDROID_TTS), fixture.results)
        assertEquals(0, fixture.fallbackCount)
        assertEquals(fixture.bargeIn.started, fixture.bargeIn.finished)
    }

    @Test
    fun cacheTimeoutThenTtsInitializationTimeoutReachCueWithoutHanging() = runTest {
        withTempDirectory { directory ->
            val file = File(directory, "slow.audio").apply { writeBytes(byteArrayOf(1, 0)) }
            val fixture = PlayerFixture(this@runTest, file)
            fixture.play()
            runCurrent()
            advanceTimeBy(CACHED_GREETING_TIMEOUT_MS)
            runCurrent()
            assertEquals(1, fixture.offlineEngines.size)
            assertEquals(0, fixture.fallbackCount)

            advanceTimeBy(TTS_INITIALIZATION_TIMEOUT_MS)
            runCurrent()
            assertEquals(1, fixture.fallbackCount)
            assertEquals(listOf(WakeGreetingPlayResult.FALLBACK_CUE), fixture.results)
            fixture.cachedEngines.single().finish(true)
            fixture.offlineEngines.single().finish(true)
            assertEquals(1, fixture.results.size)
        }
    }

    @Test
    fun ttsInitializationWatchdogIgnoresLateReadyAndCompletion() = runTest {
        val fixture = PlayerFixture(this@runTest, cachedFile = null)
        fixture.play()
        runCurrent()
        advanceTimeBy(TTS_INITIALIZATION_TIMEOUT_MS - 1L)
        runCurrent()
        assertEquals(0, fixture.fallbackCount)
        advanceTimeBy(1L)
        runCurrent()
        assertEquals(1, fixture.fallbackCount)

        val offline = fixture.offlineEngines.single()
        offline.ready()
        offline.finish(true)
        assertEquals(listOf(WakeGreetingPlayResult.FALLBACK_CUE), fixture.results)
        assertEquals(1, offline.stopCount)
    }

    @Test
    fun ttsUtteranceWatchdogBoundsAcceptedButHungSpeech() = runTest {
        val fixture = PlayerFixture(this@runTest, cachedFile = null)
        fixture.play()
        val offline = fixture.offlineEngines.single()
        offline.ready()
        runCurrent()
        advanceTimeBy(TTS_UTTERANCE_TIMEOUT_MS - 1L)
        runCurrent()
        assertEquals(0, fixture.fallbackCount)
        advanceTimeBy(1L)
        runCurrent()

        assertEquals(1, fixture.fallbackCount)
        assertEquals(listOf(WakeGreetingPlayResult.FALLBACK_CUE), fixture.results)
        offline.finish(true)
        assertEquals(1, fixture.results.size)
    }

    @Test
    fun stopInterruptsAndLateNativeCompletionCannotCallbackTwice() = runTest {
        withTempDirectory { directory ->
            val file = File(directory, "cached.audio").apply { writeBytes(byteArrayOf(1, 0)) }
            val fixture = PlayerFixture(this@runTest, file)
            fixture.play()
            val cached = fixture.cachedEngines.single()
            fixture.player.stop()
            fixture.player.stop()
            cached.finish(true)

            assertEquals(listOf(WakeGreetingPlayResult.INTERRUPTED), fixture.results)
            assertEquals(1, cached.stopCount)
            assertEquals(0, fixture.fallbackCount)
            assertEquals(fixture.bargeIn.started, fixture.bargeIn.finished)
        }
    }

    @Test
    fun newPlaybackInterruptsPreviousBeforeAcceptingItsLateEvents() = runTest {
        withTempDirectory { directory ->
            val file = File(directory, "cached.audio").apply { writeBytes(byteArrayOf(1, 0)) }
            val fixture = PlayerFixture(this@runTest, file)
            fixture.play()
            val first = fixture.cachedEngines.single()
            fixture.play()
            val second = fixture.cachedEngines[1]
            first.finish(true)
            assertEquals(listOf(WakeGreetingPlayResult.INTERRUPTED), fixture.results)
            second.finish(true)
            assertEquals(
                listOf(WakeGreetingPlayResult.INTERRUPTED, WakeGreetingPlayResult.CACHED_AUDIO),
                fixture.results,
            )
        }
    }

    @Test
    fun previewPrefetchesAndBlankTextStillGuaranteesCue() = runTest {
        val fixture = PlayerFixture(this@runTest, cachedFile = null)
        fixture.player.previewGreeting("preview")
        assertEquals(listOf("preview"), fixture.source.prefetched)
        assertEquals(1, fixture.offlineEngines.size)

        fixture.play(" \n")
        assertEquals(1, fixture.fallbackCount)
        assertEquals(listOf(WakeGreetingPlayResult.FALLBACK_CUE), fixture.results)
    }

    private fun sha256(value: String): String = MessageDigest.getInstance("SHA-256")
        .digest(value.toByteArray(Charsets.UTF_8))
        .joinToString("") { byte -> "%02x".format(byte.toInt() and 0xff) }

    private class PlayerFixture(
        scope: CoroutineScope,
        cachedFile: File?,
    ) {
        val source = FakeSource(cachedFile)
        val bargeIn = RecordingBargeIn()
        val cachedEngines = mutableListOf<FakeCachedEngine>()
        val offlineEngines = mutableListOf<FakeOfflineEngine>()
        val results = mutableListOf<WakeGreetingPlayResult>()
        var fallbackCount = 0
        val player = WakeGreetingPlayer(
            source = source,
            scope = scope,
            bargeIn = bargeIn,
            fallbackCue = { fallbackCount += 1 },
            cachedEngineFactory = { FakeCachedEngine().also(cachedEngines::add) },
            offlineEngineFactory = { FakeOfflineEngine().also(offlineEngines::add) },
        )

        fun play(text: String = "hello") = player.playGreeting(text, results::add)
    }

    private class FakeSource(
        var file: File?,
    ) : WakeGreetingSource {
        val invalidated = mutableListOf<File>()
        val prefetched = mutableListOf<String>()

        override fun findCached(text: String): File? = file

        override fun invalidate(file: File) {
            invalidated += file
            if (this.file == file) this.file = null
        }

        override fun prefetch(text: String) {
            prefetched += text
        }
    }

    private class RecordingBargeIn : WakeGreetingBargeIn {
        val started = mutableListOf<Long>()
        val finished = mutableListOf<Long>()

        override fun startPlayback(generation: Long) {
            started += generation
        }

        override fun onPlaybackFinished(generation: Long) {
            finished += generation
        }
    }

    private class FakeCachedEngine : CachedGreetingEngine {
        var startCount = 0
        var stopCount = 0
        private var completion: ((Boolean) -> Unit)? = null

        override fun start(file: File, onFinished: (Boolean) -> Unit): Boolean {
            startCount += 1
            completion = onFinished
            return true
        }

        override fun stop() {
            stopCount += 1
        }

        fun finish(success: Boolean) = completion?.invoke(success) ?: Unit
    }

    private class FakeOfflineEngine : OfflineGreetingEngine {
        var stopCount = 0
        private var readyCallback: (() -> Unit)? = null
        private var completion: ((Boolean) -> Unit)? = null

        override fun start(text: String, onReady: () -> Unit, onFinished: (Boolean) -> Unit): Boolean {
            readyCallback = onReady
            completion = onFinished
            return true
        }

        override fun stop() {
            stopCount += 1
        }

        fun ready() = readyCallback?.invoke() ?: Unit

        fun finish(success: Boolean) = completion?.invoke(success) ?: Unit
    }

    private data class RecordedRequest(
        val method: String,
        val path: String,
        val authorization: String?,
        val body: String,
    )

    private data class StubResponse(
        val status: Int = 200,
        val contentType: String? = "audio/pcm",
        val sampleRate: String? = "24000",
        val body: ByteArray = byteArrayOf(1, 0),
    )

    private class StubHub {
        private val server = HttpServer.create(InetSocketAddress(InetAddress.getLoopbackAddress(), 0), 0)
        private val responses = ConcurrentHashMap<String, StubResponse>()
        val requests = CopyOnWriteArrayList<RecordedRequest>()
        val baseUrl: String
            get() = "http://localhost:${server.address.port}"

        init {
            server.createContext("/") { exchange -> handle(exchange) }
            server.start()
        }

        fun respond(route: String, response: StubResponse) {
            responses[route] = response
        }

        fun close() = server.stop(0)

        private fun handle(exchange: HttpExchange) {
            val body = exchange.requestBody.use { it.readBytes() }.decodeToString()
            val path = exchange.requestURI.path
            requests += RecordedRequest(
                exchange.requestMethod,
                path,
                exchange.requestHeaders.getFirst("Authorization"),
                body,
            )
            val response = responses[path] ?: StubResponse(status = 404, contentType = "application/json")
            response.contentType?.let { exchange.responseHeaders.set("Content-Type", it) }
            response.sampleRate?.let { exchange.responseHeaders.set("X-Persona-Audio-Rate", it) }
            exchange.sendResponseHeaders(response.status, if (response.body.isEmpty()) -1L else response.body.size.toLong())
            if (response.body.isNotEmpty()) {
                exchange.responseBody.use { it.write(response.body) }
            }
            exchange.close()
        }
    }

    private companion object {
        const val HUB_BASE = "https://hub.example"
        const val VOLC_ROUTE = "/api/v1/extensions/volc/speech/volc/speak"
        const val VOICE_ROUTE = "/api/v1/extensions/voice/speak"

        fun withTempDirectory(block: (File) -> Unit) {
            val directory = Files.createTempDirectory("wake-greeting-test").toFile()
            try {
                block(directory)
            } finally {
                directory.deleteRecursively()
            }
        }
    }
}
