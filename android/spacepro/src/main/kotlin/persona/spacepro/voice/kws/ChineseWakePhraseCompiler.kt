package persona.spacepro.voice.kws

import java.util.Locale

/** Why a wake phrase could not be converted into a valid sherpa-onnx keyword line. */
enum class WakePhraseCompileFailureReason {
    EMPTY_DISPLAY,
    EMPTY_PRONUNCIATION,
    UNKNOWN_CHARACTER,
    UNKNOWN_PINYIN_TOKEN,
    INVALID_PRONUNCIATION,
    INVALID_BOOST_SCORE,
    INVALID_TRIGGER_THRESHOLD,
    INVALID_DISPLAY,
}

/** A machine-readable compilation failure. Nothing is dropped silently. */
data class WakePhraseCompileError(
    val display: String,
    val reason: WakePhraseCompileFailureReason,
    val message: String,
    val position: Int? = null,
    val token: String? = null,
)

/** One validated phrase and the exact sherpa-onnx line generated for it. */
data class CompiledWakePhrase(
    val display: String,
    val tokens: List<String>,
    val line: String,
)

/**
 * Result of compiling one or more phrases. When [errors] is non-empty, [keywordsText] is null so
 * a caller cannot accidentally install a partial keyword file.
 */
data class WakePhraseCompileResult(
    val phrases: List<CompiledWakePhrase> = emptyList(),
    val errors: List<WakePhraseCompileError> = emptyList(),
) {
    val isSuccess: Boolean get() = errors.isEmpty()

    val keywordsText: String?
        get() = if (isSuccess) phrases.joinToString(separator = "\n") { it.line } + "\n" else null

    fun requireKeywordsText(): String = checkNotNull(keywordsText) {
        errors.joinToString(separator = "; ") { it.message }
    }
}

/** Per-phrase options; null values inherit the compiler defaults. */
data class WakePhraseSpec(
    val display: String,
    val pronunciation: String? = null,
    val boostScore: Float? = null,
    val triggerThreshold: Float? = null,
)

/**
 * Compiles Chinese wake phrases or explicit toned pinyin into sherpa-onnx `keywords.txt` lines.
 *
 * The wenetspeech model stores initials and tone-bearing finals separately (for example
 * `n i3 h ao3`). Both numbered tones (`ni3 hao3`) and the model's raw initial/final tokens
 * (`n i3 h ao3`) are accepted. Token matching normalizes tone-marked finals as well, while the
 * generated line always uses the exact spelling from the supplied tokens file.
 */
class ChineseWakePhraseCompiler(
    tokensText: String,
    private val defaultBoostScore: Float = DEFAULT_BOOST_SCORE,
    private val defaultTriggerThreshold: Float = DEFAULT_TRIGGER_THRESHOLD,
) {
    private val vocabulary = TokenVocabulary(tokensText)

    init {
        require(vocabulary.isNotEmpty) { "tokens.txt contains no model tokens" }
        require(defaultBoostScore.isFinite() && defaultBoostScore > 0f) {
            "defaultBoostScore must be finite and positive"
        }
        require(defaultTriggerThreshold.isFinite() && defaultTriggerThreshold in 0f..1f) {
            "defaultTriggerThreshold must be finite and in [0, 1]"
        }
    }

    fun compilePhrase(
        display: String,
        pronunciation: String? = null,
        boostScore: Float? = null,
        triggerThreshold: Float? = null,
    ): WakePhraseCompileResult = compile(
        listOf(WakePhraseSpec(display, pronunciation, boostScore, triggerThreshold)),
    )

    fun compile(specs: List<WakePhraseSpec>): WakePhraseCompileResult {
        if (specs.isEmpty()) {
            return WakePhraseCompileResult(
                errors = listOf(
                    WakePhraseCompileError(
                        display = "",
                        reason = WakePhraseCompileFailureReason.EMPTY_DISPLAY,
                        message = "At least one wake phrase is required",
                    ),
                ),
            )
        }

        val phrases = ArrayList<CompiledWakePhrase>(specs.size)
        val errors = ArrayList<WakePhraseCompileError>()

        for (spec in specs) {
            val display = spec.display.trim()
            if (display.isEmpty()) {
                errors += error(spec, WakePhraseCompileFailureReason.EMPTY_DISPLAY, "Display text is empty")
                continue
            }
            if (display.any { it == '\n' || it == '\r' || it == '@' }) {
                errors += error(
                    spec,
                    WakePhraseCompileFailureReason.INVALID_DISPLAY,
                    "Display text cannot contain a newline or '@'",
                )
                continue
            }

            val boost = spec.boostScore ?: defaultBoostScore
            if (!boost.isFinite() || boost <= 0f) {
                errors += error(
                    spec,
                    WakePhraseCompileFailureReason.INVALID_BOOST_SCORE,
                    "Boost score must be finite and positive: $boost",
                )
                continue
            }
            val threshold = spec.triggerThreshold ?: defaultTriggerThreshold
            if (!threshold.isFinite() || threshold !in 0f..1f) {
                errors += error(
                    spec,
                    WakePhraseCompileFailureReason.INVALID_TRIGGER_THRESHOLD,
                    "Trigger threshold must be finite and in [0, 1]: $threshold",
                )
                continue
            }

            val pronunciation = spec.pronunciation?.trim().orEmpty()
            if (spec.pronunciation != null && pronunciation.isEmpty()) {
                errors += error(
                    spec,
                    WakePhraseCompileFailureReason.EMPTY_PRONUNCIATION,
                    "Pronunciation was provided but is empty",
                )
                continue
            }

            val conversion = if (pronunciation.isNotEmpty()) {
                tokensFromPronunciation(display, pronunciation)
            } else {
                tokensFromDisplay(display)
            }
            if (conversion.errors.isNotEmpty()) {
                errors += conversion.errors.map { (position, token, reason, message) ->
                    WakePhraseCompileError(display, reason, message, position, token)
                }
                continue
            }

            val safeDisplay = display.replace(WHITESPACE, "_")
            val tokenText = conversion.tokens.joinToString(" ")
            val boostText = formatFloat(boost)
            val thresholdText = formatFloat(threshold)
            val line = "$tokenText :$boostText #$thresholdText @$safeDisplay"
            phrases += CompiledWakePhrase(display, conversion.tokens, line)
        }

        return if (errors.isEmpty()) {
            WakePhraseCompileResult(phrases = phrases)
        } else {
            WakePhraseCompileResult(phrases = phrases, errors = errors)
        }
    }

    fun compileBuiltInPhrases(
        boostScore: Float? = null,
        triggerThreshold: Float? = null,
    ): WakePhraseCompileResult = compile(
        DEFAULT_WAKE_PHRASES.map { display ->
            WakePhraseSpec(display, boostScore = boostScore, triggerThreshold = triggerThreshold)
        },
    )

    private fun tokensFromDisplay(display: String): TokenConversion {
        BUILT_IN_PHRASE_PRONUNCIATIONS[display]?.let { pronunciation ->
            return tokensFromPronunciation(display, pronunciation)
        }

        val tokens = ArrayList<String>()
        val errors = ArrayList<TokenIssue>()
        var spokenCharacterIndex = 0
        display.forEachIndexed { index, character ->
            if (character.isWhitespace()) return@forEachIndexed
            val pronunciation = CHAR_PRONUNCIATIONS[character.toString()]
                ?: character.lowercaseChar().let { LETTER_PRONUNCIATIONS[it] }
            if (pronunciation == null) {
                errors += TokenIssue(
                    position = index,
                    token = character.toString(),
                    reason = WakePhraseCompileFailureReason.UNKNOWN_CHARACTER,
                    message = "No pinyin mapping for '$character' at index $index; provide explicit pronunciation",
                )
                return@forEachIndexed
            }
            val converted = syllableToTokens(pronunciation)
            if (converted == null) {
                errors += TokenIssue(
                    position = index,
                    token = pronunciation,
                    reason = WakePhraseCompileFailureReason.UNKNOWN_PINYIN_TOKEN,
                    message = "Model tokens do not contain the reading '$pronunciation' for '$character'",
                )
            } else {
                tokens += converted
            }
            spokenCharacterIndex++
        }
        if (spokenCharacterIndex == 0 && errors.isEmpty()) {
            errors += TokenIssue(
                position = 0,
                token = display,
                reason = WakePhraseCompileFailureReason.EMPTY_DISPLAY,
                message = "Display text has no spoken characters",
            )
        }
        return TokenConversion(tokens, errors)
    }

    private fun tokensFromPronunciation(display: String, pronunciation: String): TokenConversion {
        val tokens = ArrayList<String>()
        val errors = ArrayList<TokenIssue>()
        val parts = pronunciation.trim().split(WHITESPACE)
        var position = 0

        for (part in parts) {
            if (part.isEmpty()) continue
            val direct = vocabulary.resolve(part)
            if (direct != null) {
                tokens += direct
                position++
                continue
            }

            val syllableTokens = syllableToTokens(part)
            if (syllableTokens != null) {
                tokens += syllableTokens
            } else {
                errors += TokenIssue(
                    position = position,
                    token = part,
                    reason = WakePhraseCompileFailureReason.UNKNOWN_PINYIN_TOKEN,
                    message = "Token or pinyin syllable '$part' is absent from tokens.txt (display '$display')",
                )
            }
            position++
        }
        return TokenConversion(tokens, errors)
    }

    /**
     * Converts one toned pinyin syllable or returns null when no complete segmentation exists.
     * Both initial/final and whole-syllable token inventories are supported.
     */
    private fun syllableToTokens(syllable: String): List<String>? {
        val normalized = normalizePinyinSyllable(syllable)
        if (!PINYIN_SYLLABLE.matches(normalized)) return null

        val whole = vocabulary.resolve(normalized)
        val initial = INITIALS.firstOrNull { normalized.startsWith(it) && normalized.length > it.length }
        if (initial != null) {
            val final = normalized.substring(initial.length)
            val finalCandidates = finalCandidates(initial, final)
            val initialToken = vocabulary.resolve(initial)
            if (initialToken != null) {
                for (candidate in finalCandidates) {
                    val finalToken = vocabulary.resolve(candidate) ?: continue
                    return listOf(initialToken, finalToken)
                }
            }
        }

        // Zero-initial syllables and models that keep the whole syllable as one token.
        if (whole != null) return listOf(whole)
        return null
    }

    private fun finalCandidates(initial: String, final: String): List<String> {
        val candidates = LinkedHashSet<String>()
        candidates += final
        if (initial == "zh" || initial == "ch" || initial == "sh" || initial == "r") {
            candidates += final.replaceFirstChar { if (it == 'i') "iii" else it.toString() }
        }
        if (initial == "z" || initial == "c" || initial == "s") {
            candidates += final.replaceFirstChar { if (it == 'i') "ii" else it.toString() }
        }
        if (initial == "j" || initial == "q" || initial == "x" || initial == "y") {
            candidates += final.replaceFirst('u', 'v')
        }
        return candidates.toList()
    }

    private fun error(
        spec: WakePhraseSpec,
        reason: WakePhraseCompileFailureReason,
        message: String,
    ) = WakePhraseCompileError(display = spec.display, reason = reason, message = message)

    private data class TokenIssue(
        val position: Int,
        val token: String,
        val reason: WakePhraseCompileFailureReason,
        val message: String,
    )

    private data class TokenConversion(
        val tokens: List<String>,
        val errors: List<TokenIssue>,
    )

    private class TokenVocabulary(tokensText: String) {
        private val byCanonical = HashMap<String, String>()

        val isNotEmpty: Boolean get() = byCanonical.isNotEmpty()

        init {
            tokensText.lineSequence().forEach { line ->
                val trimmed = line.trim()
                if (trimmed.isEmpty() || trimmed.startsWith('#')) return@forEach
                val token = trimmed.split(WHITESPACE, limit = 2).firstOrNull().orEmpty()
                if (token.isEmpty()) return@forEach
                val key = canonical(token)
                val existing = byCanonical[key]
                // Prefer lowercase pinyin tokens over uppercase English letter tokens (e.g. 'l' over 'L').
                if (existing == null ||
                    (existing != existing.lowercase(Locale.ROOT) && token == token.lowercase(Locale.ROOT))
                ) {
                    byCanonical[key] = token
                }
            }
        }

        fun resolve(raw: String): String? {
            val canonical = canonical(raw)
            byCanonical[canonical]?.let { return it }
            if (canonical.endsWith('5')) {
                return byCanonical[canonical.dropLast(1)]
            }
            return byCanonical[canonical + "5"]
        }

        private fun canonical(raw: String): String {
            val lower = raw.trim().lowercase(Locale.ROOT)
            val base = StringBuilder(lower.length)
            var tone = 0
            lower.forEach { character ->
                val marked = TONE_MARKS[character]
                if (marked == null) {
                    base.append(character)
                } else {
                    base.append(marked.first)
                    tone = marked.second
                }
            }
            if (tone != 0) base.append(tone)
            return base.toString().replace('ü', 'v')
        }
    }

    companion object {
        const val DEFAULT_BOOST_SCORE = 1.5f
        const val DEFAULT_TRIGGER_THRESHOLD = 0.25f

        val DEFAULT_WAKE_PHRASES = listOf(
            "你好派森", // i18n-ignore: wake-word data
            "小派小派", // i18n-ignore: wake-word data
            "小P", // i18n-ignore: wake-word data
            "你好助手", // i18n-ignore: wake-word data
            "小派", // i18n-ignore: wake-word data
            "Hey Persona", // i18n-ignore: wake-word data
        )

        private val WHITESPACE = Regex("\\s+")
        private val PINYIN_SYLLABLE = Regex("^[a-zv]+[1-5]?$")
        private val INITIALS = listOf(
            "zh", "ch", "sh", "b", "p", "m", "f", "d", "t", "n", "l",
            "g", "k", "h", "j", "q", "x", "r", "z", "c", "s", "y", "w",
        )

        // Whole phrases whose natural pronunciation is not a simple per-character reading.
        private val BUILT_IN_PHRASE_PRONUNCIATIONS = mapOf(
            "你好派森" to "ni3 hao3 pai4 sen1", // i18n-ignore: pronunciation data
            "小派小派" to "xiao3 pai4 xiao3 pai4", // i18n-ignore
            "小P" to "xiao3 pi4", // i18n-ignore
            "你好助手" to "ni3 hao3 zhu4 shou3", // i18n-ignore
            "小派" to "xiao3 pai4", // i18n-ignore
            "Hey Persona" to "hei1 pai4 sen1 na4", // i18n-ignore
        )

        // Common characters used by wake phrases and short voice commands. Polyphonic characters
        // deliberately use one common reading; callers can supply an explicit pronunciation.
        private val CHAR_PRONUNCIATIONS = mapOf(
            "你" to "ni3", "好" to "hao3", "派" to "pai4", "森" to "sen1", // i18n-ignore
            "小" to "xiao3", "助" to "zhu4", "手" to "shou3", "嘿" to "hei1", // i18n-ignore
            "嗨" to "hai1", "喂" to "wei4", "哎" to "ai1", "呀" to "ya1", // i18n-ignore
            "我" to "wo3", "的" to "de5", "是" to "shi4", "在" to "zai4", // i18n-ignore
            "有" to "you3", "无" to "wu2", "不" to "bu4", "要" to "yao4", // i18n-ignore
            "请" to "qing3", "问" to "wen4", "帮" to "bang1", "忙" to "mang2", // i18n-ignore
            "打" to "da3", "开" to "kai1", "关" to "guan1", "闭" to "bi4", // i18n-ignore
            "停" to "ting2", "止" to "zhi3", "播" to "bo1", "放" to "fang4", // i18n-ignore
            "暂" to "zan4", "续" to "xu4", "下" to "xia4", "一" to "yi1", // i18n-ignore
            "上" to "shang4", "首" to "shou3", "音" to "yin1", "乐" to "yue4", // i18n-ignore
            "声" to "sheng1", "量" to "liang4", "大" to "da4", "点" to "dian3", // i18n-ignore
            "儿" to "er2", "说" to "shuo1", "话" to "hua4", "今" to "jin1", // i18n-ignore
            "天" to "tian1", "明" to "ming2", "日" to "ri4", "时" to "shi2", // i18n-ignore
            "间" to "jian1", "几" to "ji3", "现" to "xian4", "气" to "qi4", // i18n-ignore
            "怎" to "zen3", "么" to "me5", "样" to "yang4", "为" to "wei4", // i18n-ignore
            "什" to "shen2", "知" to "zhi1", "道" to "dao4", "吗" to "ma5", // i18n-ignore
            "呢" to "ne5", "吧" to "ba5", "啊" to "a5", "谢" to "xie4", // i18n-ignore
            "再" to "zai4", "见" to "jian4", "没" to "mei2", "系" to "xi4", // i18n-ignore
            "对" to "dui4", "错" to "cuo4", "否" to "fou3", "可" to "ke3", // i18n-ignore
            "以" to "yi3", "能" to "neng2", "会" to "hui4", "想" to "xiang3", // i18n-ignore
            "看" to "kan4", "查" to "cha2", "找" to "zhao3", "搜" to "sou1", // i18n-ignore
            "索" to "suo3", "回" to "hui2", "答" to "da2", "告" to "gao4", // i18n-ignore
            "诉" to "su4", "中" to "zhong1", "文" to "wen2", "英" to "ying1", // i18n-ignore
            "语" to "yu3", "人" to "ren2", "工" to "gong1", "智" to "zhi4", // i18n-ignore
            "理" to "li3", "伴" to "ban4", "侣" to "lv3", "帕" to "pa4", // i18n-ignore
            "尔" to "er3", "娜" to "na4", "塔" to "ta3", "米" to "mi3", // i18n-ignore
        )

        private val LETTER_PRONUNCIATIONS = mapOf(
            'p' to "pi4",
        )

        private val TONE_MARKS: Map<Char, Pair<Char, Int>> = buildMap {
            listOf(
                "āáǎà" to ('a' to 1),
                "ēéěè" to ('e' to 1),
                "īíǐì" to ('i' to 1),
                "ōóǒò" to ('o' to 1),
                "ūúǔù" to ('u' to 1),
                "ǖǘǚǜ" to ('v' to 1),
            ).forEach { (characters, baseWithTone) ->
                characters.forEachIndexed { index, character ->
                    put(character, baseWithTone.first to (index + 1))
                }
            }
        }

        private fun normalizePinyinSyllable(raw: String): String {
            val lower = raw.trim().lowercase(Locale.ROOT)
            val base = StringBuilder(lower.length)
            var tone = 0
            lower.forEach { character ->
                val marked = TONE_MARKS[character]
                if (marked == null) {
                    base.append(if (character == 'ü') 'v' else character)
                } else {
                    base.append(marked.first)
                    tone = marked.second
                }
            }
            if (tone != 0) base.append(tone)
            return base.toString()
        }

        private fun formatFloat(value: Float): String =
            String.format(Locale.US, "%.2f", value)
    }
}
