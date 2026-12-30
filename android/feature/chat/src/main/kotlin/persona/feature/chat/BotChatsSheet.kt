package persona.feature.chat

import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import java.time.Instant
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.CoreText
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatStart
import persona.core.contracts.api.BotChatUnresolved
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotTarget
import persona.core.designsystem.JCollapsibleSectionHeader
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JIcon
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSpinner
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.operationFeedback
import persona.core.designsystem.text
import persona.core.domain.sort.groupBotChats
import persona.core.domain.sort.questions
import persona.core.designsystem.R as Ds

/** How long until a chat the hub has just learned of has its session, and how often the open sheet looks for it. */
private const val ListedSoon = 3_000L
private const val ListedLooks = 5

/**
 * One bot's chats while its picker is open. A chat is started only from a list read on this connection ([fresh]) that
 * allows it. The start's identity is the repository's: whatever this page does, trying again finishes the same one.
 */
@Stable
internal class BotChatsModel(private val chats: BotChats, private val target: BotTarget) {
    var list by mutableStateOf<BotChatList?>(null); private set
    var fresh by mutableStateOf(false); private set
    var failure by mutableStateOf<Throwable?>(null); private set
    /** The closed chat being opened on its computer. */
    var opening by mutableStateOf<String?>(null); private set
    var start by mutableStateOf<BotChatStart?>(null); private set

    val canCreate: Boolean get() = fresh && list?.canCreate == true

    /** The connection the list was read on is gone: it stays to look at, and starts nothing. */
    fun stale() { fresh = false }

    suspend fun load() {
        attempt {
            val read = chats.list(target)
            start = chats.earlier(target)
            list = read
            fresh = true
        }
    }

    suspend fun open(chat: BotChat): SessionKey? {
        if (opening != null || !chat.reachable) return null
        opening = chat.chatId
        try {
            val session = attempt { chats.open(target, chat) }
            // The user picked the chat the hub could not name: that start is settled.
            if (session != null && start == BotChatStart.Unresolved) accepted()
            return session
        } finally { opening = null }
    }

    /** The new chat's session; null when it did not come back, and [start] then says what is left to do. */
    suspend fun create(): SessionKey? {
        if (!canCreate) return null
        return try {
            failure = null
            chats.create(target)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            failure = error
            start = chats.earlier(target)
            // What the hub cannot tell the list may show; nothing is started again without the user.
            if (error is BotChatUnresolved) load()
            null
        }
    }

    /** The page shows the new chat: from here on a new one is another. Goes on while the page leaves for it. */
    suspend fun accepted() = withContext(NonCancellable) { giveUp() }

    /** The user looked at the list and wants another chat: the start that never came back is given up. */
    suspend fun giveUp() { attempt { chats.accepted(target); start = null } }

    private suspend fun <T> attempt(block: suspend () -> T): T? = try {
        block().also { failure = null }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (error: Exception) {
        failure = error
        null
    }
}

/**
 * One bot's chats: the main one first, the others by their newest activity, and what it ran by itself and what was closed
 * folded under their counts. A tap opens that very chat; New chat starts one with the bot itself.
 */
@Composable
internal fun BotChatsSheet(
    bot: AgentBot, target: BotTarget, chats: BotChats, current: SessionKey?, online: Boolean,
    onDismiss: () -> Unit, onOpen: (SessionKey) -> Unit, now: Instant = remember { Instant.now() },
) {
    val model = remember(chats, target) { BotChatsModel(chats, target) }
    val scope = rememberCoroutineScope()
    val open by rememberUpdatedState(onOpen)
    // Kept over a rotation and a restart of the app: the start goes on, with the same identity.
    var creating by rememberSaveable(target.rowId, target.machineId) { mutableStateOf(false) }
    var openGroups by rememberSaveable(target.rowId, target.machineId) { mutableStateOf(emptyList<String>()) }
    // A new main chat or question changes what is listed.
    LaunchedEffect(model, online, bot.chat, bot.waiting) { if (online) model.load() else model.stale() }
    LaunchedEffect(model, creating) {
        if (!creating) return@LaunchedEffect
        snapshotFlow { model.fresh }.first { it }
        val made = model.create()
        // Nothing may suspend between the answer and the page taking it: a rotation here would forget the start's id and
        // ask for a second chat.
        creating = false
        if (made != null) { open(made); model.accepted() }
        // It may be there although its answer is not: the list is read again to look at.
        else if (model.start == BotChatStart.Unconfirmed) scope.launch { model.load() }
    }
    // An open chat the hub's list has no session for yet: it cannot be opened, and is there a moment later.
    val unlisted = model.list?.chats?.any { !it.closed && !it.reachable } == true
    LaunchedEffect(model, online, unlisted) {
        if (online && unlisted) repeat(ListedLooks) { delay(ListedSoon); model.load() }
    }
    val groups = remember(model.list) { model.list?.let { groupBotChats(it.chats) } }
    val row: @Composable (BotChat) -> Unit = { chat ->
        key(chat.chatId) {
            BotChatRow(chat, bot, current, now, busy = model.opening != null || creating, opening = model.opening == chat.chatId, online = online) {
                if (chat.sessionId != null && chat.sessionId == current?.sessionId) onDismiss()
                else scope.launch { model.open(chat)?.let { open(it) } }
            }
        }
    }
    JSheet(onDismiss = onDismiss, title = stringResource(R.string.chat_bot_chats_title, bot.name), scrollable = true) {
        val failure = model.failure
        when {
            groups == null && failure == null && online -> JLoading()
            groups == null && !online -> JNotice(stringResource(R.string.chat_bot_chats_offline), status = Status.Offline)
            // A start that did not come back is told beside New chat.
            failure != null && online && !creating && model.start == null -> JNotice(operationFeedback(failure).text.text(), Modifier.padding(bottom = Tokens.Space.s),
                status = Status.NeedsYou, actionLabel = stringResource(Ds.string.designsystem_retry), onAction = { scope.launch { model.load() } })
        }
        if (groups == null) return@JSheet
        if (model.list?.chats.isNullOrEmpty()) JEmptyState(stringResource(R.string.chat_bot_chats_empty), "", icon = PersonaIcons.personalAgents)
        val (home, others) = groups.open.partition(BotChat::home)
        home.forEach { row(it) }
        NewBotChatRow(model, creating, online) {
            if (model.start != BotChatStart.Unresolved) creating = true
            else scope.launch { model.giveUp(); if (model.start == null) creating = true }
        }
        others.forEach { row(it) }
        for ((title, folded) in listOf(R.string.chat_bot_chats_automatic to groups.automatic, R.string.chat_bot_chats_closed to groups.closed)) {
            if (folded.isEmpty()) continue
            val id = title.toString()
            val shown = id in openGroups
            // A question is never folded away: the heading's count takes its color.
            val asks = folded.any { chat -> bot.questions.any { it.sessionId != null && it.sessionId == chat.sessionId } }
            JCollapsibleSectionHeader(stringResource(title), shown, { openGroups = if (shown) openGroups - id else openGroups + id },
                count = folded.size, countTone = Status.NeedsYou.takeIf { asks }, muted = true)
            if (shown) folded.forEach { row(it) }
        }
    }
}

/**
 * New chat, a row under the main chat as on the iPhone, and what became of the last start. It is a part of Bot chats: there
 * while the user keeps that entry, and gone with it. Where the hub offers no start, the sheet says where to make one.
 */
@Composable
private fun NewBotChatRow(model: BotChatsModel, creating: Boolean, online: Boolean, onStart: () -> Unit) {
    val offered = model.list?.canCreate == true && currentConversationShell().header.shown(ConversationHeaderAction.BotChats)
    val start = model.start.takeUnless { creating }
    if (offered || creating) JRow(
        stringResource(when (start) {
            BotChatStart.Unconfirmed -> R.string.chat_bot_chat_new_retry
            BotChatStart.Unresolved -> R.string.chat_bot_chat_another
            null -> R.string.chat_bot_chat_new
        }),
        leading = { if (creating) JSpinner(Modifier.size(Tokens.Size.icon)) else JIcon(PersonaIcons.add, null, size = Tokens.Size.icon, tint = PersonaTheme.palette.accent, decorative = true) },
        value = if (creating) stringResource(R.string.chat_bot_chat_starting) else null,
        enabled = model.canCreate && online && !creating && model.opening == null,
        chevron = false,
        onClick = onStart,
    ) else if (model.list?.canCreate == false) Text(stringResource(R.string.chat_bot_chats_new_elsewhere), Modifier.padding(vertical = Tokens.Space.s),
        style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
    if (start != null) JNotice(stringResource(if (start == BotChatStart.Unresolved) R.string.chat_bot_chat_unresolved else R.string.chat_bot_chat_unconfirmed),
        Modifier.padding(vertical = Tokens.Space.xs), status = Status.NeedsYou)
}

@Composable
private fun BotChatRow(chat: BotChat, bot: AgentBot, current: SessionKey?, now: Instant, busy: Boolean, opening: Boolean, online: Boolean, onOpen: () -> Unit) {
    val asks = bot.questions.firstOrNull { it.sessionId != null && it.sessionId == chat.sessionId }
    val needsYou = stringResource(Ds.string.designsystem_status_needs_you)
    val title = if (chat.home) stringResource(Ds.string.designsystem_bot_main_chat) else chat.title ?: CoreText.of(if (chat.closed) CoreText.Key.BotChatEarlier else CoreText.Key.BotChatNew).text()
    JRow(
        title,
        subtitle = when {
            asks != null -> listOfNotNull(needsYou, asks.ask).joinToString(" · ")
            !chat.reachable -> stringResource(if (chat.closed) R.string.chat_bot_chat_elsewhere else R.string.chat_bot_chat_not_listed)
            else -> null
        },
        titleAccessory = if (asks == null) null else ({ JStatusDot(Status.NeedsYou, Modifier.padding(start = Tokens.Space.s)) }),
        value = when {
            opening -> stringResource(R.string.chat_bot_chat_opening)
            chat.lastActiveMs > 0 -> relativeTime(Instant.ofEpochMilli(chat.lastActiveMs), now, LocalResources.current)
            else -> null
        },
        selected = chat.sessionId != null && chat.sessionId == current?.sessionId,
        // A chat already on this phone opens without the hub; one to be opened on its computer first does not.
        enabled = chat.reachable && !busy && (online || chat.sessionId != null),
        chevron = false,
        onClick = onOpen,
    )
}
