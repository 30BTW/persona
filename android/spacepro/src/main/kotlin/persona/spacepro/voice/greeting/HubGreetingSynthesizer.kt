package persona.spacepro.voice.greeting

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.ResponseBody

internal const val HUB_GREETING_TIMEOUT_MS = 6_000L
internal const val MAX_HUB_GREETING_AUDIO_BYTES = 2 * 1024 * 1024

/** Hub-backed cache lookup used by the player; network work is never needed on the wake path. */
internal interface WakeGreetingSource {
    fun findCached(text: String): File?

    fun invalidate(file: File)

    fun prefetch(text: String)
}

/**
 * Prefetches short greetings through the paired Hub's pinned OkHttp client.
 *
 * Both routes answer PCM16. The PCM is wrapped as WAV before caching so Android MediaPlayer can
 * consume it without a streaming parser on the latency-sensitive wake path.
 */
class HubGreetingSynthesizer(
    hubBaseUrl: String,
    private val bearerToken: String,
    httpClient: OkHttpClient,
    private val cache: WakeGreetingCache,
    private val scope: CoroutineScope,
    private val routes: List<String> = DEFAULT_ROUTES,
) {
    private val hubBaseUrl = hubBaseUrl.trim().trimEnd('/')
    private val client = httpClient.newBuilder()
        .callTimeout(HUB_GREETING_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        .connectTimeout(HUB_GREETING_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        .readTimeout(HUB_GREETING_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        .writeTimeout(HUB_GREETING_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        .build()
    private val inFlight = ConcurrentHashMap.newKeySet<String>()

    /** Silently warms the cache on IO; duplicate requests for the same text coalesce. */
    fun prefetch(text: String) {
        val cleanText = sanitizeWakeGreetingText(text)
        if (cleanText.isEmpty()) return
        val alreadyCached = runCatching { findCached(cleanText) }.getOrNull() != null
        if (alreadyCached || !inFlight.add(cleanText)) return
        scope.launch(Dispatchers.IO) {
            val _ = runCatching { synthesizeNow(cleanText) }
        }.invokeOnCompletion { inFlight.remove(cleanText) }
    }

    internal fun findCached(text: String): File? {
        val cleanText = sanitizeWakeGreetingText(text)
        if (cleanText.isEmpty()) return null
        return routes.firstNotNullOfOrNull { route -> cache.find(hubBaseUrl, route, cleanText) }
    }

    internal fun invalidate(file: File) = cache.invalidate(file)

    /** Blocking implementation confined to prefetch IO and JVM tests. */
    internal fun synthesizeNow(text: String): File? {
        val cleanText = sanitizeWakeGreetingText(text)
        if (cleanText.isEmpty()) return null
        findCached(cleanText)?.let { return it }
        for (route in routes) {
            when (val result = fetch(route, cleanText)) {
                is FetchResult.Audio -> return cache.store(hubBaseUrl, route, cleanText, result.bytes)
                FetchResult.Retry -> Unit
                FetchResult.Stop -> return null
            }
        }
        return null
    }

    private fun fetch(route: String, text: String): FetchResult {
        val body = buildJsonObject {
            put("text", text)
            put("lang", "zh-CN")
        }.toString()
        val request = try {
            Request.Builder()
                .url(hubBaseUrl + route)
                .header("Authorization", "Bearer $bearerToken")
                .header("Content-Type", "application/json")
                .post(body.toRequestBody("application/json".toMediaType()))
                .build()
        } catch (_: IllegalArgumentException) {
            return FetchResult.Stop
        }
        return try {
            client.newCall(request).execute().use { response ->
                when (response.code) {
                    200 -> {
                        val audio = response.body ?: return@use FetchResult.Retry
                        val bytes = readLimited(audio, MAX_HUB_GREETING_AUDIO_BYTES)
                            ?: return@use FetchResult.Retry
                        val contentType = response.header("Content-Type")
                            ?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT).orEmpty()
                        val playable = when (contentType) {
                            "audio/pcm" -> pcm16ToWav(
                                bytes,
                                response.header("X-Persona-Audio-Rate")?.toIntOrNull(),
                            )

                            "audio/wav", "audio/x-wav", "audio/wave", "audio/mpeg", "audio/ogg" -> bytes
                            else -> null
                        }
                        playable?.let { audioBytes -> FetchResult.Audio(audioBytes) } ?: FetchResult.Retry
                    }

                    404, 502, 503, 504 -> FetchResult.Retry
                    else -> FetchResult.Stop
                }
            }
        } catch (_: IOException) {
            FetchResult.Retry
        } catch (_: SecurityException) {
            FetchResult.Stop
        }
    }

    private fun readLimited(body: ResponseBody, maximumBytes: Int): ByteArray? {
        if (body.contentLength() > maximumBytes) return null
        val output = ByteArrayOutputStream()
        body.byteStream().use { input ->
            val buffer = ByteArray(DEFAULT_BUFFER_SIZE)
            while (true) {
                val count = input.read(buffer)
                if (count < 0) break
                if (output.size() + count > maximumBytes) return null
                output.write(buffer, 0, count)
            }
        }
        return output.toByteArray().takeIf(ByteArray::isNotEmpty)
    }

    private sealed interface FetchResult {
        data class Audio(val bytes: ByteArray) : FetchResult

        data object Retry : FetchResult

        data object Stop : FetchResult
    }

    companion object {
        internal val DEFAULT_ROUTES = listOf(
            "/api/v1/extensions/volc/speech/volc/speak",
            "/api/v1/extensions/voice/speak",
        )
    }
}

private fun pcm16ToWav(pcm: ByteArray, sampleRate: Int?): ByteArray? {
    if (pcm.isEmpty() || pcm.size % 2 != 0 || sampleRate == null || sampleRate !in 1_000..384_000) {
        return null
    }
    val output = ByteBuffer.allocate(WAV_HEADER_BYTES + pcm.size).order(ByteOrder.LITTLE_ENDIAN)
    output.put("RIFF".toByteArray(Charsets.US_ASCII))
    output.putInt(RIFF_HEADER_BYTES + pcm.size)
    output.put("WAVE".toByteArray(Charsets.US_ASCII))
    output.put("fmt ".toByteArray(Charsets.US_ASCII))
    output.putInt(PCM_FORMAT_CHUNK_BYTES)
    output.putShort(PCM_FORMAT)
    output.putShort(MONO_CHANNELS)
    output.putInt(sampleRate)
    output.putInt(sampleRate * PCM_BYTES_PER_SECOND_PER_HZ)
    output.putShort(PCM_BLOCK_ALIGN)
    output.putShort(PCM_BITS_PER_SAMPLE)
    output.put("data".toByteArray(Charsets.US_ASCII))
    output.putInt(pcm.size)
    output.put(pcm)
    return output.array()
}

private const val WAV_HEADER_BYTES = 44
private const val RIFF_HEADER_BYTES = 36
private const val PCM_FORMAT_CHUNK_BYTES = 16
private const val PCM_FORMAT: Short = 1
private const val MONO_CHANNELS: Short = 1
private const val PCM_BYTES_PER_SECOND_PER_HZ = 2
private const val PCM_BLOCK_ALIGN: Short = 2
private const val PCM_BITS_PER_SAMPLE: Short = 16
