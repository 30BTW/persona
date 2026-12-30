package persona.feature.chat

import androidx.compose.runtime.Stable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue

/**
 * The main conversation's Clear context (#5100, guarded by #18013): `/clear` in its composer's "/" list and sent alone
 * clears it through the hub instead of going to Persona. A running turn, waiting cards or staged attachments first ask
 * in the app's own dialog. The assistant page provides it around its main conversation while the hub offers it, and
 * nothing anywhere else. [clear] runs [onFailed] when the hub did not clear it, so the composer puts `/clear` back.
 */
@Stable
class MainChatClear(
    private val needsHostConfirmation: () -> Boolean = { false },
    private val askConfirmation: ((accepted: () -> Unit) -> Unit) = { it() },
    private val clear: (onFailed: () -> Unit) -> Unit,
) {
    /** The main composer keeps this current so the title action can also honor an unsent image or file. */
    var stagedAttachments by mutableStateOf(false)

    fun request(onStart: () -> Unit = {}, onFailed: () -> Unit = {}) {
        val run = {
            onStart()
            clear(onFailed)
        }
        if (mainClearNeedsConfirmation(needsHostConfirmation(), stagedAttachments)) askConfirmation(run) else run()
    }
}

val LocalMainChatClear = compositionLocalOf<MainChatClear?> { null }

/** Whether a main-chat clear needs its confirmation dialog: work/cards from the page, or a staged attachment here. */
internal fun mainClearNeedsConfirmation(hostRisk: Boolean, stagedAttachments: Boolean): Boolean =
    hostRisk || stagedAttachments

/** A draft that is the `/clear` command alone (web `isClearCommand`): the word, nothing attached; anything more is a message. */
internal fun isMainClearCommand(text: String, attachments: Int, extraContent: Boolean, skills: Int = 0): Boolean =
    attachments == 0 && skills == 0 && !extraContent && text.trim().equals(SlashCommand.CLEAR, ignoreCase = true)
