package persona.spacepro.voice.kws

import persona.spacepro.voice.greeting.sanitizeWakeGreetingText

/** Why a phrase typed in settings cannot be used; each one has its own sentence there. */
internal enum class WakePhraseProblem { Empty, TooShort, UnknownCharacter, UnknownReading, Invalid }

internal sealed interface WakePhraseCheck {
    /** [phrase] is exactly what is saved and shown; [keywordsText] is what the engine listens for. */
    data class Accepted(val phrase: String, val keywordsText: String) : WakePhraseCheck

    /** [detail] is the character or reading at fault, or empty. */
    data class Rejected(val problem: WakePhraseProblem, val detail: String = "") : WakePhraseCheck
}

/** "x iǎo" is one syllable. A single one is spoken all day long and would keep opening the microphone. */
private const val MIN_WAKE_TOKENS = 3

/**
 * Checks a typed phrase. Chinese is read character by character; anything typed without Chinese characters may also be
 * pinyin with tone numbers, which is the way in for characters the built-in reading table does not know.
 */
internal fun ChineseWakePhraseCompiler.check(raw: String): WakePhraseCheck {
    val phrase = sanitizeWakeGreetingText(raw)
    if (phrase.isEmpty()) return WakePhraseCheck.Rejected(WakePhraseProblem.Empty)
    var result = compilePhrase(phrase)
    if (!result.isSuccess && phrase.none { Character.isIdeographic(it.code) }) {
        result = compilePhrase(phrase, pronunciation = phrase)
    }
    val error = result.errors.firstOrNull()
    if (error != null) {
        return WakePhraseCheck.Rejected(
            problem = when (error.reason) {
                WakePhraseCompileFailureReason.EMPTY_DISPLAY,
                WakePhraseCompileFailureReason.EMPTY_PRONUNCIATION,
                -> WakePhraseProblem.Empty
                WakePhraseCompileFailureReason.UNKNOWN_CHARACTER -> WakePhraseProblem.UnknownCharacter
                WakePhraseCompileFailureReason.UNKNOWN_PINYIN_TOKEN,
                WakePhraseCompileFailureReason.INVALID_PRONUNCIATION,
                -> WakePhraseProblem.UnknownReading
                WakePhraseCompileFailureReason.INVALID_DISPLAY,
                WakePhraseCompileFailureReason.INVALID_BOOST_SCORE,
                WakePhraseCompileFailureReason.INVALID_TRIGGER_THRESHOLD,
                -> WakePhraseProblem.Invalid
            },
            detail = error.token.orEmpty(),
        )
    }
    if (result.phrases.single().tokens.size < MIN_WAKE_TOKENS) return WakePhraseCheck.Rejected(WakePhraseProblem.TooShort)
    return WakePhraseCheck.Accepted(phrase, result.requireKeywordsText())
}
