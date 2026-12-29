package persona.spacepro.voice.greeting

import android.content.Context
import android.content.SharedPreferences

internal const val MAX_WAKE_GREETING_CHARS = 40

/** Persisted choices for hands-free wake and the short greeting spoken after it. */
data class WakeVoiceConfig(
    val wakeWordEnabled: Boolean = true,
    val wakePhrase: String = "小派小派", // i18n-ignore: spoken wake phrase
    val greetingEnabled: Boolean = true,
    val greetingText: String = "我在，请讲", // i18n-ignore: spoken greeting
)

/** Removes control characters and line breaks, then applies the spoken-text length budget. */
fun sanitizeWakeGreetingText(raw: String): String {
    val cleaned = raw.filterNot { character ->
        character.isISOControl() || character == '\u2028' || character == '\u2029'
    }.trim()
    val truncated = cleaned.take(MAX_WAKE_GREETING_CHARS)
    return if (truncated.lastOrNull()?.let(Character::isHighSurrogate) == true) {
        truncated.dropLast(1)
    } else {
        truncated
    }
}

internal interface WakeVoicePreferenceStore {
    fun read(): WakeVoiceConfig

    fun write(config: WakeVoiceConfig)
}

/** Pure JVM store used by unit tests; it deliberately keeps values unnormalized. */
internal class InMemoryWakeVoicePreferenceStore(
    private var value: WakeVoiceConfig = WakeVoiceConfig(),
) : WakeVoicePreferenceStore {
    @Synchronized
    override fun read(): WakeVoiceConfig = value

    @Synchronized
    override fun write(config: WakeVoiceConfig) {
        value = config
    }
}

private class SharedPreferencesWakeVoiceStore(
    private val preferences: SharedPreferences,
) : WakeVoicePreferenceStore {
    override fun read(): WakeVoiceConfig {
        val defaults = WakeVoiceConfig()
        return WakeVoiceConfig(
            wakeWordEnabled = preferences.getBoolean(KEY_WAKE_WORD_ENABLED, defaults.wakeWordEnabled),
            wakePhrase = preferences.getString(KEY_WAKE_PHRASE, defaults.wakePhrase) ?: defaults.wakePhrase,
            greetingEnabled = preferences.getBoolean(KEY_GREETING_ENABLED, defaults.greetingEnabled),
            greetingText = preferences.getString(KEY_GREETING_TEXT, defaults.greetingText)
                ?: defaults.greetingText,
        )
    }

    override fun write(config: WakeVoiceConfig) {
        preferences.edit()
            .putBoolean(KEY_WAKE_WORD_ENABLED, config.wakeWordEnabled)
            .putString(KEY_WAKE_PHRASE, config.wakePhrase)
            .putBoolean(KEY_GREETING_ENABLED, config.greetingEnabled)
            .putString(KEY_GREETING_TEXT, config.greetingText)
            .apply()
    }

    private companion object {
        const val KEY_WAKE_WORD_ENABLED = "wake_word_enabled"
        const val KEY_WAKE_PHRASE = "wake_phrase"
        const val KEY_GREETING_ENABLED = "greeting_enabled"
        const val KEY_GREETING_TEXT = "greeting_text"
    }
}

/** Normalizes every value at the storage boundary so callers never receive malformed spoken text. */
class WakeVoicePreferences internal constructor(
    private val store: WakeVoicePreferenceStore,
) {
    constructor(context: Context) : this(
        SharedPreferencesWakeVoiceStore(
            context.applicationContext.getSharedPreferences(PREFERENCES_NAME, Context.MODE_PRIVATE),
        ),
    )

    fun load(): WakeVoiceConfig = normalize(store.read())

    /** Returns the normalized value that was persisted. Blank greeting text disables the greeting. */
    fun save(config: WakeVoiceConfig): WakeVoiceConfig = normalize(config).also(store::write)

    private fun normalize(config: WakeVoiceConfig): WakeVoiceConfig {
        val greetingText = sanitizeWakeGreetingText(config.greetingText)
        val wakePhrase = sanitizeWakeGreetingText(config.wakePhrase)
            .ifEmpty { WakeVoiceConfig().wakePhrase }
        return config.copy(
            wakePhrase = wakePhrase,
            greetingEnabled = config.greetingEnabled && greetingText.isNotEmpty(),
            greetingText = greetingText,
        )
    }

    private companion object {
        const val PREFERENCES_NAME = "space_pro_wake_voice"
    }
}
