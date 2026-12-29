package persona.spacepro.voice.kws

import android.content.Context
import com.k2fsa.sherpa.onnx.FeatureConfig
import com.k2fsa.sherpa.onnx.KeywordSpotter
import com.k2fsa.sherpa.onnx.KeywordSpotterConfig
import com.k2fsa.sherpa.onnx.OnlineModelConfig
import com.k2fsa.sherpa.onnx.OnlineStream
import com.k2fsa.sherpa.onnx.OnlineTransducerModelConfig
import java.io.File
import java.io.IOException

/** One accepted wake-word detection. [keyword] is the display text after `@`. */
data class WakeWordHit(
    val keyword: String,
    val tokens: List<String> = emptyList(),
    val rawKeyword: String = keyword,
    val detectedAtMs: Long = System.currentTimeMillis(),
)

/** Small JVM-friendly boundary around the native keyword spotter. */
interface WakeWordSpotter {
    /** Feeds up to [count] 16 kHz mono PCM-16 samples and returns at most one detection. */
    fun feedPcm16(samples: ShortArray, count: Int): WakeWordHit?

    /** Clears the current decoder state without releasing resources. */
    fun reset()

    /** Releases native resources. Subsequent calls are harmless no-ops. */
    fun close()
}

/**
 * Suppresses repeated detections for [cooldownMs]. The first hit is accepted; a hit at exactly
 * [cooldownMs] after the previous accepted hit is allowed.
 */
class WakeWordCooldownGate(
    private val cooldownMs: Long = 1_500L,
    private val clock: () -> Long = { System.nanoTime() / NANOS_PER_MILLI },
) {
    private val lock = Any()
    private var lastAcceptedAtMs: Long? = null

    init {
        require(cooldownMs > 0L) { "cooldownMs must be positive" }
    }

    fun tryAccept(nowMs: Long = clock()): Boolean = synchronized(lock) {
        val previous = lastAcceptedAtMs
        if (previous != null && nowMs - previous < cooldownMs) {
            return@synchronized false
        }
        lastAcceptedAtMs = nowMs
        true
    }

    fun reset() = synchronized(lock) {
        lastAcceptedAtMs = null
    }

    companion object {
        private const val NANOS_PER_MILLI = 1_000_000L
    }
}

/**
 * sherpa-onnx transducer KWS implementation.
 *
 * Use [fromAssets] to copy the small model out of `assets/` once and construct a file-based
 * spotter. File-based native loading is deliberate: it lets [keywordsFile] be either the copied
 * default asset or a compiled phrase file in `cacheDir`, whereas the asset-backed native loader
 * expects every path to be asset-relative.
 */
class SherpaOnnxWakeWordDetector private constructor(
    private val spotter: KeywordSpotter,
    private val cooldownGate: WakeWordCooldownGate,
) : WakeWordSpotter {
    private val stream: OnlineStream = spotter.createStream()

    @Volatile
    private var closed = false

    @Synchronized
    override fun feedPcm16(samples: ShortArray, count: Int): WakeWordHit? {
        if (closed) return null
        require(count in 0..samples.size) { "count=$count is outside samples.size=${samples.size}" }
        if (count == 0) return null

        val floats = FloatArray(count) { index -> samples[index] / 32_768.0f }
        stream.acceptWaveform(floats, SAMPLE_RATE_HZ)

        while (spotter.isReady(stream)) {
            spotter.decode(stream)
            val result = spotter.getResult(stream)
            val rawKeyword = result.keyword?.trim().orEmpty()
            if (rawKeyword.isEmpty()) continue

            spotter.reset(stream)
            if (!cooldownGate.tryAccept()) return null

            val display = rawKeyword.substringAfterLast('@', rawKeyword)
                .ifBlank { rawKeyword }
                .trim()
            return WakeWordHit(
                keyword = display,
                tokens = result.tokens?.toList().orEmpty(),
                rawKeyword = rawKeyword,
            )
        }
        return null
    }

    @Synchronized
    override fun reset() {
        if (closed) return
        spotter.reset(stream)
        cooldownGate.reset()
    }

    @Synchronized
    override fun close() {
        if (closed) return
        closed = true
        val _ = runCatching { stream.release() }
        val _ = runCatching { spotter.release() }
    }

    companion object {
        const val SAMPLE_RATE_HZ = 16_000
        const val MODEL_ASSET_DIR = "kws/wenetspeech-3.3m"
        const val DEFAULT_KEYWORDS_ASSET_PATH = "$MODEL_ASSET_DIR/keywords.txt"
        private const val MODEL_CACHE_DIR = "kws/wenetspeech-3.3m-2024-01-01-v1"

        /**
         * @param keywordsFile absolute path to a compiled keywords file, or
         * [DEFAULT_KEYWORDS_ASSET_PATH]/null for the bundled default phrases.
         */
        fun fromAssets(
            context: Context,
            keywordsFile: String? = null,
            numThreads: Int = 2,
            boostScore: Float = ChineseWakePhraseCompiler.DEFAULT_BOOST_SCORE,
            triggerThreshold: Float = ChineseWakePhraseCompiler.DEFAULT_TRIGGER_THRESHOLD,
            cooldownMs: Long = 1_500L,
        ): SherpaOnnxWakeWordDetector {
            require(numThreads > 0) { "numThreads must be positive" }
            val model = prepareModelFiles(context)
            val keywordPath = when {
                keywordsFile == null || keywordsFile == DEFAULT_KEYWORDS_ASSET_PATH -> model.keywords
                else -> {
                    val custom = File(keywordsFile)
                    require(custom.isFile) { "Custom keywords file does not exist: $keywordsFile" }
                    custom.absolutePath
                }
            }

            val config = KeywordSpotterConfig(
                featConfig = FeatureConfig(sampleRate = SAMPLE_RATE_HZ, featureDim = 80),
                modelConfig = OnlineModelConfig(
                    transducer = OnlineTransducerModelConfig(
                        encoder = model.encoder,
                        decoder = model.decoder,
                        joiner = model.joiner,
                    ),
                    tokens = model.tokens,
                    numThreads = numThreads,
                    provider = "cpu",
                ),
                keywordsFile = keywordPath,
                keywordsScore = boostScore,
                keywordsThreshold = triggerThreshold,
            )
            val native = KeywordSpotter(null, config)
            return SherpaOnnxWakeWordDetector(native, WakeWordCooldownGate(cooldownMs))
        }

        /** Writes validated compiled phrases where [fromAssets] can read them. */
        fun writeCustomKeywordsFile(context: Context, keywordsText: String): File {
            val directory = File(context.cacheDir, "kws").apply { mkdirs() }
            val destination = File(directory, "custom-keywords.txt")
            val temporary = File(directory, "custom-keywords.txt.tmp")
            temporary.writeText(keywordsText)
            if (!temporary.renameTo(destination)) {
                destination.delete()
                if (!temporary.renameTo(destination)) {
                    throw IOException("Could not install custom wake keywords at ${destination.absolutePath}")
                }
            }
            return destination
        }

        private fun prepareModelFiles(context: Context): ModelFiles {
            val assets = context.assets
            val names = assets.list(MODEL_ASSET_DIR)?.toList().orEmpty()
            require(names.isNotEmpty()) { "Missing KWS assets: $MODEL_ASSET_DIR" }

            val encoder = selectModel(names, "encoder")
                ?: throw IOException("No encoder .onnx in $MODEL_ASSET_DIR")
            val decoder = selectModel(names, "decoder")
                ?: throw IOException("No decoder .onnx in $MODEL_ASSET_DIR")
            val joiner = selectModel(names, "joiner")
                ?: throw IOException("No joiner .onnx in $MODEL_ASSET_DIR")
            val tokens = names.firstOrNull { it == "tokens.txt" }
                ?: throw IOException("Missing tokens.txt in $MODEL_ASSET_DIR")
            val keywords = names.firstOrNull { it == "keywords.txt" }
                ?: throw IOException("Missing keywords.txt in $MODEL_ASSET_DIR")

            val destination = File(context.filesDir, MODEL_CACHE_DIR).apply { mkdirs() }
            for (name in listOf(encoder, decoder, joiner, tokens, keywords)) {
                copyAssetIfNeeded(context, name, destination)
            }
            return ModelFiles(
                encoder = File(destination, encoder).absolutePath,
                decoder = File(destination, decoder).absolutePath,
                joiner = File(destination, joiner).absolutePath,
                tokens = File(destination, tokens).absolutePath,
                keywords = File(destination, keywords).absolutePath,
            )
        }

        private fun selectModel(names: List<String>, role: String): String? = names
            .filter { it.startsWith("$role-") && it.endsWith(".onnx") }
            .minWithOrNull(
                compareBy<String> { !it.contains(".int8.") }
                    .thenBy { it.length }
                    .thenBy { it },
            )

        private fun copyAssetIfNeeded(context: Context, name: String, destination: File) {
            val target = File(destination, name)
            if (target.isFile && target.length() > 0L) return

            val temporary = File(destination, "$name.tmp")
            context.assets.open("$MODEL_ASSET_DIR/$name").use { input ->
                temporary.outputStream().use { output -> input.copyTo(output) }
            }
            if (!temporary.renameTo(target)) {
                target.delete()
                if (!temporary.renameTo(target)) {
                    throw IOException("Could not install KWS asset $name")
                }
            }
        }
    }

    private data class ModelFiles(
        val encoder: String,
        val decoder: String,
        val joiner: String,
        val tokens: String,
        val keywords: String,
    )
}

/** Acceptance-friendly alias for the implementation named in the integration plan. */
typealias SherpaOnnxWakeWordSpotter = SherpaOnnxWakeWordDetector
