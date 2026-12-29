package persona.core.domain.sort

import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.countsAsNeedsYou
import persona.core.contracts.SessionKey
import persona.core.contracts.parseTime
import java.time.Instant

/**
 * One row of the Agents tab's Needs you (spec/fixtures/needs-you, the iOS app's `AgentsNeedsYou`): a session that waits
 * for the user with its pending cards, oldest first, or a card on no session by itself. The tab's badge counts these
 * rows, so it reads the number iOS and the web read: sessions, never cards (docs/assistant/managers.md "Counts").
 */
data class NeedsYouRow(val key: SessionKey, val cards: List<Interaction>, val since: Instant?) {
    /** `agent:<machine>/<session>`, or `card:<id>` for a card on no session, as the shared fixture names rows. */
    val id: String
        get() = cards.singleOrNull()?.takeIf { it.sessionId.isEmpty() }?.let { "card:${it.id}" } ?: "agent:${key.path}"
}

/** A hidden session or its hidden home cannot add a pending card to a visible list or count. */
fun Interaction.isDirectoryVisible(sessions: Map<SessionKey, Session>): Boolean =
    sessions[sessionKey]?.hiddenByDirectory != true && sessions[homeKey]?.hiddenByDirectory != true

/** Hidden rows and rows folded under them contribute no waiting state. */
fun directoryVisibleSessions(sessions: List<Session>): List<Session> {
    val hidden = sessions.filter(Session::hiddenByDirectory).mapTo(HashSet(), Session::key)
    if (hidden.isEmpty()) return sessions
    return sessions.filterNot { it.hiddenByDirectory || it.foldedUnderKey?.let(hidden::contains) == true }
}

/** The Agents tab lists one authoritative card per request from visible agents outside the Persona tab. Archived
 *  sessions and archived card homes are neither listed nor counted (U8-LISTED-NOT-COUNTED: archived rows have no row). */
fun needsYouCards(cards: List<Interaction>, sessions: Map<SessionKey, Session>): List<Interaction> =
    cards.filter {
        !it.isDisplayMirror && it.isDirectoryVisible(sessions) &&
            sessions[it.sessionKey]?.archived != true && sessions[it.homeKey]?.archived != true &&
            (sessions[it.homeKey] ?: sessions[it.sessionKey])?.assistant != true
    }

/** The sessions that wait for the user whether or not a card was read; never the Persona tab's own conversations
 *  and never archived sessions. */
fun needsYouWaiting(sessions: List<Session>): List<Session> =
    foldedSessions(directoryVisibleSessions(sessions)).filter { !it.assistant && !it.archived && it.agentState == AgentState.NeedsYou }

/**
 * The rows for [cards] (pending) and [waiting] (sessions in Needs you): a session's cards under it, oldest first, the
 * session waiting while it has one whatever its state says; a session with no card read (a prompt only its terminal
 * shows) and each card on no session are rows of their own. Rows go oldest first, by their oldest card or, with none,
 * by when the session started waiting.
 */
fun needsYouRows(cards: List<Interaction>, waiting: List<Session>): List<NeedsYouRow> {
    val rows = ArrayList<NeedsYouRow>()
    val at = HashMap<SessionKey, Int>()
    cards.distinctBy { it.id }.sortedBy { parseTime(it.createdAt) ?: Instant.MIN }.forEach { card ->
        val i = at[card.homeKey]
        when {
            card.sessionId.isEmpty() -> rows += NeedsYouRow(card.sessionKey, listOf(card), parseTime(card.createdAt))
            i != null -> rows[i] = rows[i].copy(cards = rows[i].cards + card)
            else -> {
                at[card.homeKey] = rows.size
                rows += NeedsYouRow(card.homeKey, listOf(card), parseTime(card.createdAt))
            }
        }
    }
    waiting.filter { !it.archived }.forEach { session ->
        val home = session.foldedUnderKey ?: session.key
        if (home !in at) {
            at[home] = rows.size
            rows += NeedsYouRow(home, emptyList(), parseTime(session.stateSince ?: session.updatedAt))
        }
    }
    // Stable: rows that started waiting at the same moment keep the order they came in.
    return rows.withIndex().sortedWith(compareBy({ it.value.since ?: Instant.MIN }, { it.index })).map { it.value }
}

/**
 * The rows the Agents tab's badge counts: a session's row when its manager counts it (`view.counted`, #15397: not a
 * quiet task's, a muted one's or one whose cards its supervisor holds), and a card on no listed session unless [mutes]
 * mute where it was asked. The blank page's Needs you lists these too (#4339 C17), so it counts what the badge counts.
 */
fun needsYouBadgeRows(rows: List<NeedsYouRow>, sessions: Map<SessionKey, Session>, mutes: AgentPreferences): List<NeedsYouRow> =
    rows.filter { row ->
        val session = sessions[row.key]
        if (session?.archived == true) false else session?.countsAsNeedsYou ?: !mutes.mutes(row.key.path, null)
    }

/** The Agents tab's badge: how many [needsYouBadgeRows] there are. */
fun needsYouBadge(rows: List<NeedsYouRow>, sessions: Map<SessionKey, Session>, mutes: AgentPreferences): Int =
    needsYouBadgeRows(rows, sessions, mutes).size

/** One badge tally: the counted rows and how many of them are waiting bot Home Chats (`Session.bot.home`). A bot Home
 *  Chat stays listed and counted once; `botHomes` reports it without changing the count (U8-LISTED-NOT-COUNTED). */
data class NeedsYouBadgeTally(val count: Int, val botHomes: Int)

fun needsYouBadgeTally(rows: List<NeedsYouRow>, sessions: Map<SessionKey, Session>, mutes: AgentPreferences): NeedsYouBadgeTally {
    val counted = needsYouBadgeRows(rows, sessions, mutes)
    return NeedsYouBadgeTally(
        count = counted.size,
        botHomes = counted.count { sessions[it.key]?.bot?.home == true },
    )
}

/** How many of the counted Agents badge rows are waiting bot Home Chats (`bot_homes`). */
fun needsYouBotHomes(rows: List<NeedsYouRow>, sessions: Map<SessionKey, Session>, mutes: AgentPreferences): Int =
    needsYouBadgeTally(rows, sessions, mutes).botHomes
