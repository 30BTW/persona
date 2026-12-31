package persona.feature.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.flowOf
import persona.core.contracts.OrcaOnly
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.resultUnknown
import persona.core.designsystem.JCard
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JPage
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons

// A bot's chat while the bot is handled in Orca only (docs/android/android.md "A bot handled in Orca only"): the page stays
// where it is and says so, in place of the conversation and everything that could be done with it.

/**
 * The bot of a page whose chat is handled in Orca only: its [name], where this phone knows one. Not [known]: the app has just
 * started and is still reading what it kept of its bots, so a bot's page draws nothing of the chat yet.
 */
@Stable
data class BotInOrca(val name: String?, val known: Boolean = true)

/**
 * The bot of the chat [key] while it is handled in Orca only; null for every other chat, which the hub is asked nothing for.
 * The page remembers whose chat it is, since its row leaves the list, also over a restart, and follows the bots until it may
 * open again.
 */
@Composable
fun rememberBotInOrca(key: SessionKey, session: Session?, bots: AgentBots?): BotInOrca? {
    val source = remember(bots) { bots?.orcaOnly ?: flowOf(OrcaOnly()) }
    val held by source.collectAsStateWithLifecycle((source as? StateFlow)?.value ?: OrcaOnly())
    val kept = remember(bots) { bots?.restored ?: flowOf(true) }
    val restored by kept.collectAsStateWithLifecycle((kept as? StateFlow)?.value ?: true)
    var id by rememberSaveable(key.path) { mutableStateOf("") }
    var name by rememberSaveable(key.path) { mutableStateOf("") }
    val bot = session?.bot ?: SessionBot(id = id, name = name)
    LaunchedEffect(bot) { id = bot.id; name = bot.name }
    val inOrca = held.holds(key, bot)
    val owner = LocalLifecycleOwner.current
    LaunchedEffect(bots, inOrca, owner) { if (inOrca && bots != null) owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) { bots.follow() } }
    val known = restored || inOrca
    return if (inOrca || !known && bot.id.isNotEmpty()) BotInOrca(bot.name.takeIf(String::isNotBlank), known) else null
}

/**
 * What stands in the chat's place. The words that are only on this phone, the [composer]'s draft and the [unsent] messages, can
 * be read, selected and copied; nothing here sends, answers, reads or opens anything.
 */
@Composable
fun BotInOrcaPage(bot: BotInOrca, composer: ChatComposerState?, unsent: List<OutboxMessage>, onBack: (() -> Unit)?) {
    JPage(bot.name ?: stringResource(R.string.chat_bot_in_orca_default), onBack = onBack) { padding ->
        if (bot.known) Column(Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(horizontal = Tokens.Space.l),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            val kept = composer?.hasContent == true || unsent.isNotEmpty()
            JEmptyState(stringResource(R.string.chat_bot_in_orca), stringResource(if (kept) R.string.chat_bot_in_orca_why_kept else R.string.chat_bot_in_orca_why),
                Modifier.testTag("bot-in-orca"), icon = PersonaIcons.personalAgents)
            val draft = composer?.draft
            val files = draft?.attachments.orEmpty().size
            if (composer?.hasContent == true) KeptWords(stringResource(R.string.chat_bot_in_orca_draft), draft?.text.orEmpty(),
                if (files > 0) pluralStringResource(R.plurals.chat_bot_in_orca_files, files, files) else null)
            unsent.forEach { message ->
                KeptWords(stringResource(if (message.state.resultUnknown) R.string.chat_bot_in_orca_uncertain else R.string.chat_bot_in_orca_unsent), message.text)
            }
        }
    }
}

/** What of [this] the page lists for the chat: a message that is on its way, or that has arrived, is none of them. */
fun List<OutboxMessage>.unsentTo(chat: SessionKey): List<OutboxMessage> = filter {
    it.session == chat && it.state !in setOf(DeliveryState.Sent, DeliveryState.Held, DeliveryState.Sending)
}

@Composable
private fun KeptWords(title: String, text: String, note: String? = null) {
    JCard {
        Text(title, style = PersonaTheme.type.label, color = PersonaTheme.palette.ink2)
        if (text.isNotBlank()) SelectionContainer {
            Text(text, Modifier.fillMaxWidth().padding(top = Tokens.Space.xs), style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
        }
        note?.let { Text(it, Modifier.padding(top = Tokens.Space.xs), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2) }
    }
}
