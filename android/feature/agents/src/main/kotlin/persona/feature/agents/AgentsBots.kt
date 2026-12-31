package persona.feature.agents

import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.navigation3.runtime.NavKey
import java.time.Instant
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.update
import persona.core.contracts.Interaction
import persona.core.contracts.isGenericTitle
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotQuestion
import persona.core.designsystem.AgentBotQuestionRow
import persona.core.designsystem.AgentBotRow
import persona.core.designsystem.AgentTreeHeader
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.agentMark
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.sort.AgentBotLine
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentQuickFilter
import persona.core.domain.sort.NeedsYouRow
import persona.core.domain.sort.activeAt
import persona.core.domain.sort.agentBotRows
import persona.core.domain.sort.answeredInMainChat
import persona.core.domain.sort.asSession
import persona.core.domain.sort.chatOf
import persona.core.domain.sort.likeNamedBots
import persona.core.domain.sort.isFoldedSide
import persona.core.domain.sort.line
import persona.core.domain.sort.questions
import persona.core.domain.sort.waitingBotsBeside
import persona.core.domain.sort.waitsForYou
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.designsystem.R as Ds

// The Bots section at the top of the Agents list (docs/android/android.md "Bots").

/** What the section draws: the user's bots across hubs, and whether it is folded. A page without one has no bot to show. */
internal data class AgentBotsSection(
    val rows: List<AgentBot>, val folded: Boolean = false,
    /** The chat last opened from its bot's row, not from its own row in the list. */
    val opened: SessionKey? = null,
) {
    /** One row is lit beside an open chat, the one it was opened from: here its bot's, or the question's that led to it. */
    fun lights(detail: NavKey?): Boolean = opened != null && !folded && isSessionSelected(detail, opened) &&
        rows.any { bot -> bot.chat == opened || bot.questions.any { bot.chatOf(it) == opened } }
}

/**
 * The page with the section on it: the paired hubs' [bots] under the page's own search, filters, assistant and hub group.
 * None in History, which lists what has ended.
 */
internal fun AgentsPageState.withBots(
    bots: List<AgentBot>, folded: Boolean = false, opened: SessionKey? = null, now: Instant = Instant.now(),
): AgentsPageState {
    val leftOut = botsLeftOut ?: return this
    if (bots.isEmpty()) return this
    val rows = agentBotRows(bots.filter { it.machineId !in leftOut }, settings.copy(now = now)) { id -> machines.firstOrNull { it.id == id }?.displayName }
    return if (rows.isEmpty()) this else copy(bots = AgentBotsSection(rows, folded, opened))
}

/** The section while the list holds still under a scroll: only what begins or stops needing the user lands, in its place. */
internal fun AgentBotsSection.landCritical(latest: AgentBotsSection?): AgentBotsSection {
    val now = latest?.rows.orEmpty().associateBy(AgentBot::itemKey)
    val landed = rows.map { held -> now[held.itemKey]?.takeIf { it.waitsForYou != held.waitsForYou || it.needsYou != held.needsYou || it.waiting != held.waiting || it.chat != held.chat } ?: held }
    return if (landed == rows) this else copy(rows = landed)
}

/** The bots answer the search or the filter by themselves: the list says nothing of finding no session. */
internal val AgentsPageState.botsAnswer: Boolean
    get() = bots != null && (settings.query.isNotBlank() || settings.quick != AgentQuickFilter.All)

/** The section's last taps: its fold, ahead of its save or for the search it was made in, with the page build that shows it; the chat opened. */
internal data class AgentBotsTap(val kept: Boolean? = null, val inSearch: String? = null, val epoch: Int = 0, val opened: SessionKey? = null)

/** Current bots, disk-restore flag, and user taps combined into one emission for [AgentsViewModel]. */
internal data class AgentBotsSnapshot(
    val bots: List<AgentBot> = emptyList(),
    val restored: Boolean = true,
    val tap: AgentBotsTap = AgentBotsTap(),
)

/** The paired hubs' bots for the Agents list, and the section's fold: kept on this phone, forgotten with a search that made it. */
internal class AgentBotsState(private val service: AgentBots) {
    private val tap = MutableStateFlow(AgentBotsTap())
    val all: Flow<List<AgentBot>> get() = service.bots
    val reopening: Flow<Set<SessionKey>> get() = service.reopening

    /** Live bot rows, disk-restore readiness, and section taps. StateFlows emit immediately without a blank placeholder frame. */
    val snapshot: Flow<AgentBotsSnapshot> = combine(
        if (service.bots is StateFlow) service.bots else service.bots.onStart { emit(emptyList()) },
        if (service.restored is StateFlow) service.restored else service.restored.onStart { emit(true) },
        tap,
        ::AgentBotsSnapshot,
    )

    fun fold(folded: Boolean, query: String, epoch: Int) = tap.update {
        if (query.isEmpty()) it.copy(kept = folded, epoch = epoch) else it.copy(inSearch = query.takeIf { folded }, epoch = epoch)
    }

    /** The chat opened from its bot's row; null once a row of the list is opened instead. */
    fun opened(chat: SessionKey?) = tap.update { it.copy(opened = chat) }

    /** Keeps the bots current while a screen shows them; each [refresh] reads them again. */
    suspend fun follow(refresh: Flow<Int>) = refresh.collectLatest { service.follow() }
}

/**
 * Where a question opens: the chat that asked it, which shows every card it waits on. A closed chat is folded under the
 * bot's main one, whose page an ordinary route would open instead, so it is named as a page of its own.
 */
internal fun questionRoute(chat: SessionKey, question: BotQuestion, row: Session?): ChatRoute =
    ChatRoute(chat.machineId, chat.sessionId, kind = ConversationKind.Agent, side = question.closed || row?.isFoldedSide == true)

/**
 * How many of the waiting bots' chats the Needs you filter adds to the waiting sessions' [rows]: those the tab's badge counts
 * and the list leaves to the section. None on a [page] that does not show the section.
 */
@Composable
internal fun rememberWaitingBotsBeside(page: AgentsPageState?, rows: List<NeedsYouRow>, sessions: Map<SessionKey, Session>, pending: List<Interaction>): Int {
    val waiting = page?.waitingBots.orEmpty()
    val mutes = page?.preferences?.mutes ?: AgentPreferences()
    return remember(waiting, rows, sessions, pending, mutes) { waitingBotsBeside(waiting, rows.mapTo(HashSet()) { it.key }, sessions, pending, mutes) }
}

/** What a card says when its answer goes to the bot's main chat, since the chat that asked is closed; null wherever that is not certain. */
@Composable
internal fun rememberAnswerNotes(model: AgentsViewModel, sessions: List<Session>): (Interaction) -> String? {
    val bots by remember(model) { model.followedBots }.collectAsStateWithLifecycle(emptyList())
    val reopening by remember(model) { model.reopeningChats }.collectAsStateWithLifecycle(emptySet())
    val res = agentResources()
    return remember(bots, reopening, sessions, res) {
        { card ->
            card.answeredInMainChat(bots, sessions, reopening)?.let { home ->
                res.getString(R.string.agents_answer_in_main_chat, sessions.firstOrNull { it.key == home }?.bot?.name.orEmpty())
            }
        }
    }
}

/**
 * The section's heading and, while it is open, a row for each bot with the questions it waits on. Whether a question's chat is
 * closed its own row in [sessions] says, and the question's mark, which follows it, only for a chat that is not listed. What the
 * chat is called, only the bot's present row says (#50636). A waiting card of the chat in [cards] that has no title takes the
 * name away as well, since an older hub leaves it in the row; one that has a title gives none.
 */
internal fun LazyListScope.agentsBotsItems(
    section: AgentBotsSection?, now: Instant, detail: NavKey?, computer: (AgentBot) -> String?,
    sessions: List<Session>, cards: List<Interaction>, onFold: () -> Unit,
    onOpen: (AgentBot) -> Unit, onQuestion: (AgentBot, BotQuestion) -> Unit,
) {
    if (section == null) return
    val rows = section.rows
    val likeNamed = likeNamedBots(rows)
    // A step under the section, folded or open, before what the list goes on with.
    fun below(end: Boolean) = if (end) Modifier.padding(bottom = Tokens.Space.s) else Modifier
    item("bots", contentType = "section") {
        AgentTreeHeader(stringResource(R.string.agents_bots), section.folded, onFold, below(section.folded), first = true, icon = PersonaIcons.personalAgents,
            counts = listOf(Status.NeedsYou to rows.count(AgentBot::waitsForYou),
                Status.Working to rows.count { it.status == AgentBotStatus.Working && !it.waitsForYou }),
            count = rows.size, countLabel = pluralStringResource(R.plurals.agents_bots_count, rows.size, rows.size))
    }
    if (!section.folded) rows.forEachIndexed { index, bot ->
        val last = index == rows.lastIndex
        val asked = bot.questions
        item(bot.itemKey, contentType = "bot") {
            BotRow(bot, now, GroupPosition(first = index == 0, last = last && asked.isEmpty()),
                selected = bot.chat?.let { isSessionSelected(detail, it) } == true, computer = if (bot in likeNamed) computer(bot) else null,
                onOpen = { onOpen(bot) }, modifier = below(last && asked.isEmpty()))
        }
        itemsIndexed(asked, key = { _, question -> "${bot.itemKey}/${question.id}" }, contentType = { _, _ -> "bot-question" }) { at, question ->
            val end = last && at == asked.lastIndex
            val chat = bot.chatOf(question)
            val session = sessions.firstOrNull { it.key == chat }
            val closed = session?.let { !it.isLive } ?: question.closed
            val unnamed = cards.any { it.sessionKey == chat && (it.bot?.untitled == true || session?.bot?.untitled == true || isGenericTitle(it.sessionTitle)) }
            // The main chat is lit as its bot's own row, a question's other chat as the question's.
            BotQuestionRow(bot, if (unnamed) question.copy(chatTitle = null) else question, closed, computer(bot), GroupPosition(first = false, last = end),
                selected = chat != null && chat != bot.chat && isSessionSelected(detail, chat),
                onOpen = if (chat == null) null else ({ onQuestion(bot, question) }), modifier = below(end))
        }
    }
}

/** Two paired hubs may each have a bot of one id, on computers of their own. */
private val AgentBot.itemKey: String get() = "bot:$machineId/$id"

@Composable
private fun BotRow(bot: AgentBot, now: Instant, position: GroupPosition, selected: Boolean, computer: String?, onOpen: () -> Unit, modifier: Modifier) {
    val line = bot.line
    // Only while it waits, so the number, the filter and the heading's count say the same.
    val waiting = if (bot.waitsForYou) bot.needsYou else 0
    val preview = (line as? AgentBotLine.Words)?.text
    val time = relativeTime(agentResources(), bot.activeAt, now)
    // Read as one: its name, its state, how much needs the user, then the words the row shows.
    val needsYou = stringResource(Ds.string.designsystem_status_needs_you)
    val spoken = listOfNotNull(
        bot.name,
        computer,
        bot.status.words.takeUnless { bot.status == AgentBotStatus.NeedsYou && waiting > 0 },
        if (waiting > 0) stringResource(Ds.string.designsystem_count_spoken, needsYou, waiting) else null,
        preview,
        time.takeIf { waiting == 0 && it.isNotEmpty() },
    ).joinToString(stringResource(Ds.string.designsystem_separator))
    val mark = remember(bot) { if (bot.agent == null) null else bot.asSession.agentMark }
    AgentBotRow(bot.id, bot.name, bot.status.tone, spoken, onOpen, modifier, agentMark = mark,
        statusText = (line as? AgentBotLine.State)?.status?.words, preview = preview, waiting = waiting, time = time,
        position = position, selected = selected, place = computer)
}

/** A question in the chat that asked it. One no list has is read here and answered where the bot lives. */
@Composable
private fun BotQuestionRow(bot: AgentBot, question: BotQuestion, closed: Boolean, computer: String?, position: GroupPosition, selected: Boolean,
    onOpen: (() -> Unit)?, modifier: Modifier) {
    val chat = when {
        // Handled in Orca only: which chat asked is not told, so nothing is said of it.
        bot.blocked -> null
        question.sessionId != null && question.sessionId == bot.sessionId -> stringResource(R.string.agents_bot_question_main)
        question.chatTitle != null -> stringResource(R.string.agents_bot_question_in, question.chatTitle.orEmpty())
        else -> stringResource(R.string.agents_bot_question_other)
    }
    val place = listOfNotNull(
        chat,
        stringResource(R.string.agents_bot_question_closed).takeIf { closed },
        if (onOpen == null) stringResource(R.string.agents_bot_question_unavailable, computer ?: bot.machineName ?: bot.machineId)
        else stringResource(R.string.agents_bot_question_terminal).takeIf { question.terminalOnly },
    ).joinToString(" \u00B7 ")
    val ask = question.ask ?: stringResource(Ds.string.designsystem_status_needs_you)
    AgentBotQuestionRow(ask, place, listOf(bot.name, ask, place).joinToString(stringResource(Ds.string.designsystem_separator)), onOpen, modifier,
        hasMark = bot.agent != null, position = position, selected = selected)
}

/** A bot's state in the list's colors: a paused one is as quiet as an idle one. */
private val AgentBotStatus.tone: Status get() = when (this) {
    AgentBotStatus.NeedsYou -> Status.NeedsYou
    AgentBotStatus.Working -> Status.Working
    AgentBotStatus.Paused, AgentBotStatus.Idle -> Status.Idle
    AgentBotStatus.Unavailable -> Status.Offline
}

/** A bot's state in words: the list's own, and the word for a computer that is offline for one out of reach. */
private val AgentBotStatus.words: String @Composable get() = stringResource(when (this) {
    AgentBotStatus.NeedsYou -> Ds.string.designsystem_status_needs_you
    AgentBotStatus.Working -> Ds.string.designsystem_status_working
    AgentBotStatus.Paused -> R.string.agents_bot_paused
    AgentBotStatus.Idle -> Ds.string.designsystem_core_phase_idle
    AgentBotStatus.Unavailable -> Ds.string.designsystem_offline
})
