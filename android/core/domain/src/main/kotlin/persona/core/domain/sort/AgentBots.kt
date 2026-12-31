package persona.core.domain.sort

import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.SessionListCounts

// The Agents list's Bots section (docs/android/android.md "Bots"): which of the user's bots it lists, in which order, and
// what their rows say. A bot's state, words and counts are the hub's (`AgentBot`); nothing here works them out again.

/** What a bot's row says under its name: words of its own, or its state in the list's words. */
sealed interface AgentBotLine {
    data class Words(val text: String) : AgentBotLine
    data class State(val status: AgentBotStatus) : AgentBotLine
}

/**
 * What it asks while it needs you, else what it is doing, else its newest words, else what it is for; null for nothing.
 * With its questions listed under it ([AgentBot.waiting]) the row says only that it needs you: each question is said once,
 * on the line that opens the chat it was asked in.
 */
val AgentBot.line: AgentBotLine?
    get() = when (status) {
        AgentBotStatus.NeedsYou -> ask?.takeIf { waiting.isEmpty() }?.let(AgentBotLine::Words) ?: AgentBotLine.State(status)
        AgentBotStatus.Working, AgentBotStatus.Paused, AgentBotStatus.Unavailable -> AgentBotLine.State(status)
        AgentBotStatus.Idle -> (preview ?: purpose)?.let(AgentBotLine::Words)
    }

/**
 * It waits for you: what the Needs you filter keeps, what the section's heading counts and what stands first. The hub says
 * so ([AgentBot.status]); one that names no bot id counts an item of a bot out of reach as well, as it always has.
 */
val AgentBot.waitsForYou: Boolean get() = status == AgentBotStatus.NeedsYou || (botId == null && needsYou > 0)

/** The questions drawn under the bot's row: only while it waits, so a line never outlives the state above it. */
val AgentBot.questions: List<BotQuestion> get() = if (waitsForYou) waiting else emptyList()

/** The chat [question] was asked in; null while it cannot be opened from here. Never the bot's main chat in its place. */
fun AgentBot.chatOf(question: BotQuestion): SessionKey? = question.sessionId?.let { SessionKey(machineId, it) }

/** The bot whose chat [session] is: the same id on the same computer, never the name. */
fun List<AgentBot>.owning(session: Session): AgentBot? =
    session.bot?.id?.takeIf(String::isNotEmpty)?.let { id -> firstOrNull { it.botId == id && it.machineId == session.machineId } }

/**
 * How many rows the tab's badge counts for the [waiting] bots beyond the list's own [rows]: the Needs you filter adds them,
 * so its number is the badge's. A question waits in the row of its chat, or of the chat that one is folded into (its [cards]
 * say so, else its session), on the bot's own computer, and a row counts once. What the badge leaves out ([needsYouBadgeRows])
 * is left out here too, though its bot still waits. A bot whose waiting chats the hub does not name counts by its main chat,
 * unless a chat of its has a row: its session says whose it is, or the card in it, which stays when the session is no longer listed.
 */
fun waitingBotsBeside(waiting: List<AgentBot>, rows: Set<SessionKey>, sessions: Map<SessionKey, Session>,
    cards: List<Interaction> = emptyList(), mutes: AgentPreferences = AgentPreferences()): Int {
    fun shown(key: SessionKey) = sessions[key]?.let { it.archived || it.hiddenByDirectory } != true
    val own = cards.filterNot { it.isDisplayMirror }
    val homes = own.associate { it.sessionKey to it.homeKey }
    val beside = HashSet<SessionKey>()
    var withoutChat = 0
    for (bot in waiting) {
        val asking = bot.waiting.mapNotNull(bot::chatOf)
        val main = bot.chat
        when {
            asking.isNotEmpty() -> asking.filter(::shown).mapTo(beside) { homes[it] ?: sessions[it]?.foldedUnderKey ?: it }
            rows.any { key -> key == main || bot.botId != null && key.machineId == bot.machineId && sessions[key]?.bot?.id == bot.botId } ||
                bot.botId != null && own.any { it.bot?.id == bot.botId && it.machineId == bot.machineId && it.homeKey in rows } -> Unit
            main == null -> withoutChat++
            else -> beside += main
        }
    }
    return withoutChat + needsYouBadgeRows((beside - rows).filter(::shown).map { NeedsYouRow(it, emptyList(), null) }, sessions, mutes).size
}

/** Bots another one shares its name with: only their rows say which computer they are on. */
fun likeNamedBots(bots: List<AgentBot>): Set<AgentBot> =
    bots.groupBy { it.name.trim().lowercase() }.values.filter { it.size > 1 }.flatten().toSet()

/**
 * Waiting first, then pinned, then the newest activity; the row's id and its computer settle the rest, so the same bots
 * stand in the same order after every start, across paired hubs and on a hub that lists them in none.
 */
val agentBotOrder: Comparator<AgentBot> = compareByDescending(AgentBot::waitsForYou)
    .thenByDescending(AgentBot::pinned)
    .thenByDescending(AgentBot::activeAtMs)
    .thenBy(AgentBot::id)
    .thenBy(AgentBot::machineId)

/** Its last activity; null when the hub does not say. */
val AgentBot.activeAt: Instant? get() = activeAtMs.takeIf { it > 0 }?.let(Instant::ofEpochMilli)

/**
 * The bot as a session of its computer, for the rules that read one: a search's conditions ([AgentQuery.admits]) and the
 * agent's mark. Never listed, opened or counted as a session.
 */
val AgentBot.asSession: Session
    get() = Session(machineId = machineId, sessionId = sessionId ?: id, title = name, agent = agent, agentLabelHint = agentLabel,
        state = when (status) {
            AgentBotStatus.NeedsYou -> AgentState.NeedsYou
            AgentBotStatus.Working -> AgentState.Working
            AgentBotStatus.Paused, AgentBotStatus.Idle -> AgentState.Idle
            AgentBotStatus.Unavailable -> AgentState.Offline
        }.wire, updatedAt = activeAt?.toString())

/**
 * The bots the section lists under the list's [settings], in [agentBotOrder]: every one, under Needs you the ones that wait
 * for you, under any other quick filter none (it leaves the section out). The computer filter applies. A search looks for
 * its words in a bot's name and reads its conditions as for a session; [machineName] is what the list calls a computer.
 */
fun agentBotRows(bots: List<AgentBot>, settings: AgentListSettings, machineName: (String) -> String? = { null }): List<AgentBot> {
    if (settings.quick != AgentQuickFilter.All && settings.quick != AgentQuickFilter.NeedsYou) return emptyList()
    val query = AgentQuery.parse(settings.query)
    return bots.filter { bot ->
        (settings.quick == AgentQuickFilter.All || bot.waitsForYou) &&
            (settings.machineFilter.isEmpty() || settings.machineFilter == bot.machineId) &&
            query.terms.all { bot.name.contains(it, ignoreCase = true) } &&
            (query.conditions.isEmpty() || query.admits(bot.asSession, pinned = false, machineName(bot.machineId) ?: bot.machineName, settings.now, words = false))
    }.sortedWith(agentBotOrder)
}

/**
 * The Home Chats the Bots section currently covers under [settings]: each bot the section shows that has an open chat.
 * A bot with no open chat, or one hidden by the computer filter or search, is not covered, so its session stays reachable.
 */
fun botHomeChatsCoveredBy(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<SessionKey> = agentBotRows(bots, settings, machineName).mapNotNullTo(HashSet(), AgentBot::chat)

/**
 * The Home Chats the Agents list leaves out of its drawn rows while the Bots section is shown (#42034).
 *
 * Under [AgentQuickFilter.All] and [AgentQuickFilter.NeedsYou] the section itself is visible, so every bot row it draws
 * covers its Home Chat. Under the other quick filters (Working, Unread, BackgroundWaiting, Terminal, Feishu) the section
 * is omitted, yet the bots that have a row under All remain covered so tapping a quick filter never brings a bot's Home
 * Chat back. Quick-filter counts always use the unfiltered (`All`) set ([AgentListSettings.allCoveredBotHomes]) so the
 * numbers never change when switching filters.
 */
fun coveredBotHomesForList(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<SessionKey> {
    if (bots.isEmpty()) return emptySet()
    val effective = if (settings.quick == AgentQuickFilter.All || settings.quick == AgentQuickFilter.NeedsYou) settings
    else settings.copy(quick = AgentQuickFilter.All)
    return botHomeChatsCoveredBy(bots, effective, machineName)
}

/** Applies both drawn ([AgentListSettings.coveredBotHomes]) and counted ([AgentListSettings.allCoveredBotHomes]) bot coverage sets (#42034). */
fun AgentListSettings.withCoveredBotHomes(
    bots: List<AgentBot>,
    machineName: (String) -> String? = { null },
): AgentListSettings = copy(
    coveredBotHomes = coveredBotHomesForList(bots, this, machineName),
    allCoveredBotHomes = coveredBotHomesForList(bots, copy(quick = AgentQuickFilter.All), machineName),
)

/** True when this session is a bot's Home Chat that the Bots section already covers. */
fun Session.isCoveredBotHome(coveredBotHomes: Set<SessionKey>): Boolean =
    bot?.home == true && key in coveredBotHomes

/**
 * Computers whose bots with an open Home Chat all have a row in the unfiltered (`All`) Bots section under [settings]
 * (#42034). Used on paged hubs to decide where the hub's `bot_homes` counts may be subtracted without inspecting the
 * loaded page: a computer whose bots are left out by a computer filter, another assistant/group, or a search that
 * hides any of its bots is excluded so bots without a row in the section remain counted.
 */
fun coveredBotMachinesForCounts(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<String> {
    val withChat = bots.filter { it.chat != null }
    if (withChat.isEmpty()) return emptySet()
    val shown = agentBotRows(withChat, settings.copy(quick = AgentQuickFilter.All), machineName)
        .groupingBy(AgentBot::machineId).eachCount()
    if (shown.isEmpty()) return emptySet()
    val totalByMachine = withChat.groupingBy(AgentBot::machineId).eachCount()
    return buildSet {
        for ((machineId, total) in totalByMachine) {
            if (shown[machineId] == total) add(machineId)
        }
    }
}

/**
 * Subtracts [SessionListCounts.botHomes] from every dimension of this counts snapshot when [coveredMachines] covers
 * every computer with bot Home Chats in [SessionListCounts.botHomes] (#42034).
 *
 * Returns this snapshot unchanged when [SessionListCounts.botHomes] is null (a hub without `bot_homes`, or zero bot
 * Home Chats), empty, or includes a computer outside [coveredMachines].
 */
fun SessionListCounts.withoutCoveredBotHomes(coveredMachines: Set<String>): SessionListCounts {
    val bh = botHomes ?: return this
    if (bh.total <= 0 || coveredMachines.isEmpty()) return this
    val machines = bh.machine.keys
    if (machines.isEmpty() || !coveredMachines.containsAll(machines)) return this
    fun minusMap(base: Map<String, Int>, sub: Map<String, Int>): Map<String, Int> =
        if (sub.isEmpty()) base
        else buildMap(base.size) {
            for ((k, v) in base) {
                val kept = (v - (sub[k] ?: 0)).coerceAtLeast(0)
                if (kept > 0) put(k, kept)
            }
        }
    val nextState = minusMap(state, bh.state)
    val nextBg = (backgroundWaiting - bh.backgroundWaiting).coerceAtLeast(0)
        .coerceAtMost(nextState[AgentState.Working.wire] ?: 0)
    val nextAgentUnread = (agentIntroducedUnread - bh.agentIntroducedUnread).coerceAtLeast(0)
        .coerceAtMost(nextState[AgentState.Unread.wire] ?: 0)
    return copy(
        total = (total - bh.total).coerceAtLeast(0),
        machine = minusMap(machine, bh.machine),
        project = minusMap(project, bh.project),
        group = minusMap(group, bh.group),
        state = nextState,
        backgroundWaiting = nextBg,
        paneSource = minusMap(paneSource, bh.paneSource),
        agentIntroducedUnread = nextAgentUnread,
        botHomes = null,
    )
}

/** How many bot Home Chats on [machineId] to subtract from a per-machine count when covered by the Bots section (#42034). */
fun SessionListCounts.coveredMachineBotHomes(machineId: String, coveredMachines: Set<String>): Int =
    if (machineId in coveredMachines) (botHomes?.machine?.get(machineId) ?: 0).coerceAtLeast(0) else 0
