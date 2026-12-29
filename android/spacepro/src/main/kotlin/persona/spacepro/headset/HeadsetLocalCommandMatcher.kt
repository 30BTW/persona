package persona.spacepro.headset

/**
 * Local headset short commands that are safe to run without the hub.
 *
 * Matching is whole-sentence exact only: a compound sentence (a person's name, "然后", "发给", clause punctuation),
 * a negation or a reported quote never matches and is routed to the hub instead. This deliberately does not reuse any
 * substring intent matcher.
 */
internal sealed interface HeadsetLocalCommand {
    data class SetVolume(val percent: Int) : HeadsetLocalCommand
    data class AdjustVolume(val deltaPercent: Int) : HeadsetLocalCommand
    data class SetBrightness(val percent: Int) : HeadsetLocalCommand
    data class AdjustBrightness(val deltaPercent: Int) : HeadsetLocalCommand
    data object QueryBattery : HeadsetLocalCommand
    data object QueryNetwork : HeadsetLocalCommand
    data class OpenApp(val target: HeadsetAppTarget) : HeadsetLocalCommand
    data object SwitchStreaming : HeadsetLocalCommand
    data class MediaControl(val action: HeadsetMediaAction) : HeadsetLocalCommand
}

internal object HeadsetLocalCommandMatcher {
    /** Step applied by "音量调大/调小" and "亮度调高/调低". */
    const val STEP_PERCENT: Int = 10

    private const val PCT = "(?:百分之\\s*)?([0-9]{1,3}|[零〇一二两三四五六七八九十百]+)\\s*%?" // i18n-ignore: on-device speech phrase matched on headset
    private const val POLITE = "^(?:请|帮我)?\\s*" // i18n-ignore: on-device speech phrase matched on headset

    private val NEGATION_OR_REPORT_MARKERS = listOf(
        "不要", "别", "不用", "不必", "无需", "不是", "他说", "她说", "刚才说", "听说", // i18n-ignore: on-device speech phrase matched on headset
        "如果说", "假如", "要是", "吗", "为什么", "能不能", "可不可以", "要不要", "有没有", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val COMPOUND_MARKERS = listOf(
        "然后", "接着", "并且", "以及", "顺便", "同时", "之后", "发给", "发送", "告诉", "通知", // i18n-ignore: on-device speech phrase matched on headset
        "转发", "分享", "回复", "打电话", "语音", "给", "对", "向", "跟", "和", "与", "并", "再", "又", "也", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val CLAUSE_SEPARATORS = listOf("，", ",", "；", ";", "、", "：", ":", "。", "．", "\n") // i18n-ignore: on-device speech phrase matched on headset

    private val QUOTES = listOf("\"", "'", "“", "”", "‘", "’", "「", "」", "『", "』") // i18n-ignore: on-device speech phrase matched on headset

    private val ASCII_COMPOUND = Regex("\\b(then|and|send|tell|notify|share|forward|to)\\b")

    private val VOLUME_SET = Regex("${POLITE}把?\\s*音量(?:调到|调成|调至|设为|设置为|调整到)\\s*$PCT$") // i18n-ignore: on-device speech phrase matched on headset
    private val VOLUME_SET_EN = Regex("$POLITE(?:set\\s+)?volume\\s+(?:to\\s+)?$PCT$")
    private val VOLUME_MAX = Regex("${POLITE}把?\\s*音量(?:调到|调成|调至|设为|设置为)?\\s*(?:最大|最高)$") // i18n-ignore: on-device speech phrase matched on headset
    private val VOLUME_MIN = Regex("${POLITE}把?\\s*音量(?:调到|调成|调至|设为|设置为)?\\s*(?:最小|最低)$") // i18n-ignore: on-device speech phrase matched on headset
    private val VOLUME_MUTE = Regex("$POLITE(?:静音|开启静音|mute)$") // i18n-ignore: on-device speech phrase matched on headset
    private val VOLUME_UP = Regex(
        "$POLITE(?:把?\\s*音量(?:调大|调高|增大|大一点|大点|加一点|加一档)|调大音量|调高音量|音量(?:加|调大)|volume\\s+up)$", // i18n-ignore: on-device speech phrase matched on headset
    )
    private val VOLUME_DOWN = Regex(
        "$POLITE(?:把?\\s*音量(?:调小|调低|减小|小一点|小点|减一点|减一档)|调小音量|调低音量|音量(?:减|调小)|volume\\s+down)$", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val BRIGHTNESS_SET = Regex("${POLITE}把?\\s*(?:屏幕)?亮度(?:调到|调成|调至|设为|设置为|调整到)\\s*$PCT$") // i18n-ignore: on-device speech phrase matched on headset
    private val BRIGHTNESS_SET_EN = Regex("$POLITE(?:set\\s+)?brightness\\s+(?:to\\s+)?$PCT$")
    private val BRIGHTNESS_MAX = Regex("${POLITE}把?\\s*(?:屏幕)?亮度(?:调到|调成|调至|设为|设置为)?\\s*(?:最大|最高)$") // i18n-ignore: on-device speech phrase matched on headset
    private val BRIGHTNESS_MIN = Regex("${POLITE}把?\\s*(?:屏幕)?亮度(?:调到|调成|调至|设为|设置为)?\\s*(?:最小|最低)$") // i18n-ignore: on-device speech phrase matched on headset
    private val BRIGHTNESS_UP = Regex(
        "$POLITE(?:把?\\s*(?:屏幕)?亮度(?:调大|调高|调亮|增大|亮一点|大一点)|调高亮度|调亮屏幕|亮度(?:加|调高)|brightness\\s+up)$", // i18n-ignore: on-device speech phrase matched on headset
    )
    private val BRIGHTNESS_DOWN = Regex(
        "$POLITE(?:把?\\s*(?:屏幕)?亮度(?:调小|调低|调暗|减小|暗一点|小一点)|调低亮度|调暗屏幕|亮度(?:减|调低)|brightness\\s+down)$", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val BATTERY_QUERY = Regex(
        "$POLITE(?:看看|查一下|查看|看一下|告诉我)?\\s*(?:还有多少电|还剩多少电|电量还剩多少|电量多少|现在电量多少|多少电|电量|电池电量|剩余电量|battery)$", // i18n-ignore: on-device speech phrase matched on headset
    )
    private val NETWORK_QUERY = Regex(
        "$POLITE(?:看看|查一下|查看|看一下|告诉我)?\\s*(?:现在什么网络|当前什么网络|当前网络|网络状态|什么网络|连的什么网|连的什么网络|网络怎么样|网络|network)$", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val OPEN_APP = Regex("$POLITE(?:打开|启动|开启|open|launch)\\s*(.+)$") // i18n-ignore: on-device speech phrase matched on headset
    private val SWITCH_STREAMING = Regex(
        "$POLITE(?:切到|切换到|切去|进入|打开|连接|连上|连到)\\s*(?:串流|电脑|串流模式|电脑串流|streaming)$", // i18n-ignore: on-device speech phrase matched on headset
    )

    private val MEDIA_PLAY = Regex("$POLITE(?:播放|开始播放|继续播放|继续|播放音乐|play)$") // i18n-ignore: on-device speech phrase matched on headset
    private val MEDIA_PAUSE = Regex("$POLITE(?:暂停|暂停播放|暂停音乐|pause)$") // i18n-ignore: on-device speech phrase matched on headset
    private val MEDIA_TOGGLE = Regex("$POLITE(?:播放暂停|播放/暂停|toggle)$") // i18n-ignore: on-device speech phrase matched on headset
    private val MEDIA_NEXT = Regex("$POLITE(?:下一首|下一曲|下一首歌|切歌|换一首|next\\s+track|next)$") // i18n-ignore: on-device speech phrase matched on headset
    private val MEDIA_PREVIOUS = Regex("$POLITE(?:上一首|上一曲|上一首歌|previous\\s+track|previous)$") // i18n-ignore: on-device speech phrase matched on headset
    private val MEDIA_STOP = Regex("$POLITE(?:停止播放|停止音乐|关闭音乐|stop\\s+music|stop)$") // i18n-ignore: on-device speech phrase matched on headset

    /**
     * Returns the local command only when the whole sentence is an exact, retractable device command; returns null
     * for everything that must go to the hub.
     */
    fun match(sentence: String): HeadsetLocalCommand? {
        val normalized = normalize(sentence) ?: return null
        if (isUnsafe(normalized)) return null

        return matchVolume(normalized)
            ?: matchBrightness(normalized)
            ?: matchMedia(normalized)
            ?: when {
                BATTERY_QUERY.matches(normalized) -> HeadsetLocalCommand.QueryBattery
                NETWORK_QUERY.matches(normalized) -> HeadsetLocalCommand.QueryNetwork
                SWITCH_STREAMING.matches(normalized) -> HeadsetLocalCommand.SwitchStreaming
                OPEN_APP.matches(normalized) -> {
                    val raw = OPEN_APP.matchEntire(normalized)?.groupValues?.getOrNull(1)?.trim().orEmpty()
                    if (raw.isEmpty()) null else HeadsetAppTarget.fromAlias(raw)?.let(HeadsetLocalCommand::OpenApp)
                }
                else -> null
            }
    }

    private fun matchVolume(normalized: String): HeadsetLocalCommand? {
        if (VOLUME_MAX.matches(normalized)) return HeadsetLocalCommand.SetVolume(100)
        if (VOLUME_MIN.matches(normalized)) return HeadsetLocalCommand.SetVolume(0)
        if (VOLUME_MUTE.matches(normalized)) return HeadsetLocalCommand.SetVolume(0)
        if (VOLUME_UP.matches(normalized)) return HeadsetLocalCommand.AdjustVolume(STEP_PERCENT)
        if (VOLUME_DOWN.matches(normalized)) return HeadsetLocalCommand.AdjustVolume(-STEP_PERCENT)
        for (regex in listOf(VOLUME_SET, VOLUME_SET_EN)) {
            val match = regex.matchEntire(normalized) ?: continue
            val token = match.groupValues.getOrNull(1) ?: continue
            val percent = parsePercent(token) ?: return null
            return HeadsetLocalCommand.SetVolume(percent)
        }
        return null
    }

    private fun matchBrightness(normalized: String): HeadsetLocalCommand? {
        if (BRIGHTNESS_MAX.matches(normalized)) return HeadsetLocalCommand.SetBrightness(100)
        if (BRIGHTNESS_MIN.matches(normalized)) return HeadsetLocalCommand.SetBrightness(0)
        if (BRIGHTNESS_UP.matches(normalized)) return HeadsetLocalCommand.AdjustBrightness(STEP_PERCENT)
        if (BRIGHTNESS_DOWN.matches(normalized)) return HeadsetLocalCommand.AdjustBrightness(-STEP_PERCENT)
        for (regex in listOf(BRIGHTNESS_SET, BRIGHTNESS_SET_EN)) {
            val match = regex.matchEntire(normalized) ?: continue
            val token = match.groupValues.getOrNull(1) ?: continue
            val percent = parsePercent(token) ?: return null
            return HeadsetLocalCommand.SetBrightness(percent)
        }
        return null
    }

    private fun matchMedia(normalized: String): HeadsetLocalCommand? = when {
        MEDIA_TOGGLE.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Toggle)
        MEDIA_PLAY.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Play)
        MEDIA_PAUSE.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Pause)
        MEDIA_NEXT.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Next)
        MEDIA_PREVIOUS.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Previous)
        MEDIA_STOP.matches(normalized) -> HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Stop)
        else -> null
    }

    private fun normalize(sentence: String): String? {
        if (sentence.isBlank()) return null
        val asciiDigits = buildString(sentence.length) {
            for (ch in sentence) {
                append(
                    when (ch) {
                        in '０'..'９' -> ('0' + (ch.code - '０'.code))
                        '％' -> '%'
                        '＇', '\'' -> '\''
                        else -> ch
                    },
                )
            }
        }
        val collapsed = asciiDigits.trim().lowercase().replace(Regex("\\s+"), " ")
        val stripped = collapsed.trimEnd('。', '.', '!', '！', '?', '？', '~', '～', '…', ' ')
        return stripped.trim().takeIf(String::isNotEmpty)
    }

    private fun isUnsafe(normalized: String): Boolean {
        if (NEGATION_OR_REPORT_MARKERS.any(normalized::contains)) return true
        if (COMPOUND_MARKERS.any(normalized::contains)) return true
        if (CLAUSE_SEPARATORS.any(normalized::contains)) return true
        if (QUOTES.any(normalized::contains)) return true
        if (ASCII_COMPOUND.containsMatchIn(normalized)) return true
        return false
    }

    internal fun parsePercent(token: String): Int? {
        val text = token.trim().removeSuffix("%").trim()
        if (text.isEmpty()) return null
        if (text.all { it in '0'..'9' }) return text.toIntOrNull()?.takeIf { it in 0..100 }
        if (text.any { it in '0'..'9' }) return null
        return parseChineseNumber(text)?.takeIf { it in 0..100 }
    }

    private fun parseChineseNumber(text: String): Int? {
        if (text == "零" || text == "〇") return 0 // i18n-ignore: on-device speech phrase matched on headset
        val digits = mapOf(
            '零' to 0, '〇' to 0, '一' to 1, '二' to 2, '两' to 2, '三' to 3, '四' to 4,
            '五' to 5, '六' to 6, '七' to 7, '八' to 8, '九' to 9,
        )
        var total = 0
        var current = 0
        var sawAny = false
        for (ch in text) {
            when (ch) {
                '十' -> {
                    total += (if (current == 0) 1 else current) * 10
                    current = 0
                    sawAny = true
                }
                '百' -> {
                    total += (if (current == 0) 1 else current) * 100
                    current = 0
                    sawAny = true
                }
                else -> {
                    val digit = digits[ch] ?: return null
                    current = digit
                    sawAny = true
                }
            }
        }
        return if (sawAny) total + current else null
    }
}
