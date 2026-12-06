package persona.core.domain.tasks

import persona.core.contracts.FeedItem
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft

/** A message waiting for Send in a conversation's Needs you: an Inbox reply draft, or a message card of its feed. */
sealed interface TrayDraft {
    val id: String
    val title: String
    val text: String
    data class Inbox(val draft: AssistantInboxDraft) : TrayDraft {
        override val id get() = draft.itemId
        override val title get() = draft.title
        override val text get() = draft.suggestion.text
    }
    data class Feed(val item: FeedItem) : TrayDraft {
        override val id get() = item.field("item_id") ?: item.ref ?: item.id
        override val title get() = item.field("chat") ?: item.field("title").orEmpty()
        override val text get() = item.field("draft").orEmpty()
    }
}

/** The drafts waiting for Send: the Inbox's, then the feed's message cards that carry one, each item once. */
fun trayDrafts(inbox: List<AssistantInboxDraft>, feed: List<FeedItem>): List<TrayDraft> =
    (inbox.map { TrayDraft.Inbox(it) } + feed.filter { it.kind == "message" && it.canSend && it.field("draft")?.isNotBlank() == true }
        .map { TrayDraft.Feed(it) }).distinctBy { it.id }

/** The sessions of [conversation]'s open tasks' Agents, in [conversation]'s group: their cards are its tray's too. */
fun conversationTaskKeys(todos: List<Todo>, conversation: SessionKey): Set<SessionKey> =
    todos.filter { it.origin == conversation.sessionId && it.doneAt == null }
        .flatMap { t -> t.activeAgents.map { GroupKeys.key(SessionKey(it.machineId, it.sessionId), GroupKeys.namespaceOf(conversation.machineId)) } }
        .toSet()

/**
 * The cards [conversation]'s Needs you tray may show, out of [pending] (the hub's cards, the ones answered here left
 * out): in its group, its own, its tasks' Agents' ([taskKeys]) and the Agents of the manager it belongs to ([owner];
 * an Agent with no manager is [defaultManager]'s).
 */
fun trayRequests(
    conversation: SessionKey,
    pending: List<Interaction>,
    sessions: List<Session>,
    taskKeys: Set<SessionKey>,
    owner: String,
    defaultManager: String,
): List<Interaction> {
    val namespace = GroupKeys.namespaceOf(conversation.machineId)
    val ownedAgents = sessions.asSequence()
        .filter { !it.assistant && (it.manager ?: defaultManager) == owner }
        .map { it.key }
        .toHashSet()
    return pending.filter { request ->
        GroupKeys.namespaceOf(request.machineId) == namespace &&
            (request.sessionKey == conversation || request.sessionKey in taskKeys || GroupKeys.rawKey(request.sessionKey) in ownedAgents)
    }
}

/** One row of a conversation's Needs you tray. */
sealed interface TrayNeedsYouRow {
    val key: String

    /** A card to answer: an asking task's or Agent's oldest ([entry]), or one of the conversation's own (no entry). */
    data class Card(val request: Interaction, val entry: NeedsYouEntry? = null) : TrayNeedsYouRow {
        override val key get() = entry?.key ?: "request:${request.id}"
    }

    /** A task waiting for the owner's decision, review or approval. */
    data class Task(val entry: NeedsYouEntry.Task) : TrayNeedsYouRow {
        override val key get() = entry.key
    }

    /** A plan waiting for Start. */
    data class Plan(val entry: NeedsYouEntry.Plan) : TrayNeedsYouRow {
        override val key get() = entry.key
    }

    /** A message waiting for Send. */
    data class Draft(val draft: TrayDraft) : TrayNeedsYouRow {
        override val key get() = "draft:${if (draft is TrayDraft.Feed) draft.item.id else draft.id}"
    }
}

/**
 * A conversation's Needs you (the tray above its composer), as the app draws it: the tasks and Agents that ask, one row
 * each with their oldest card; the conversation's own cards; plans waiting for Start; tasks waiting for the owner's
 * decision (a supervisor's needs_user, a review to accept, a hold only the owner lifts); then the drafts waiting for Send.
 * [count] is its rows and [rows] are in the tray's order, grouped by supervising conversation as [groups] says. The tray
 * and the home-screen widget both read it, so the widget's number and banner are the tray's (#23995).
 */
data class TrayNeedsYou(
    val conversation: String,
    val asking: List<NeedsYouEntry>,
    val own: List<Interaction>,
    val plans: List<NeedsYouEntry.Plan>,
    val deciding: List<NeedsYouEntry.Task>,
    val drafts: List<TrayDraft>,
    val groups: List<NeedsYouGroup>,
) {
    val count: Int get() = asking.size + own.size + plans.size + deciding.size + drafts.size

    /** Every row, in the order the tray lists them: group by group, the asking ones, the own cards, plans, decisions, drafts. */
    val rows: List<TrayNeedsYouRow> by lazy {
        groups.flatMap { group ->
            val keys = group.entries.mapTo(HashSet()) { it.key }
            val home = group.conversation == conversation
            asking.filter { it.key in keys }.mapNotNull { entry -> entry.firstAsk()?.let { TrayNeedsYouRow.Card(it, entry) } } +
                own.takeIf { home }.orEmpty().map { TrayNeedsYouRow.Card(it) } +
                plans.filter { it.key in keys }.map { TrayNeedsYouRow.Plan(it) } +
                deciding.filter { it.key in keys }.map { TrayNeedsYouRow.Task(it) } +
                drafts.takeIf { home }.orEmpty().map { TrayNeedsYouRow.Draft(it) }
        }
    }

    /** The row the tray lists first; null when nothing waits. */
    val first: TrayNeedsYouRow? get() = rows.firstOrNull()

    private fun NeedsYouEntry.firstAsk(): Interaction? = when (this) {
        is NeedsYouEntry.Task -> asks.firstOrNull()
        is NeedsYouEntry.Agent -> asks.firstOrNull()
        else -> null
    }
}

/**
 * [conversation]'s Needs you out of its [entries] ([assistantEntries]), the cards it may show ([requests], see
 * [trayRequests]) and the Inbox's drafts for its manager ([inbox]). [groupByOrigin]: the main conversation's "Fold
 * background rounds" (#4314), which groups the rows by supervising conversation.
 */
fun trayNeedsYou(
    conversation: String,
    entries: AssistantEntries,
    requests: List<Interaction>,
    inbox: List<AssistantInboxDraft>,
    groupByOrigin: Boolean,
): TrayNeedsYou {
    val needs = entries.needsYou
    val asking = needs.filter { (it as? NeedsYouEntry.Task)?.asks?.isNotEmpty() == true || (it as? NeedsYouEntry.Agent)?.asks?.isNotEmpty() == true }
    val askingKeys = asking.mapTo(HashSet()) { it.key }
    return TrayNeedsYou(
        conversation = conversation,
        asking = asking,
        // the conversation's own cards (Persona asking) are always the user's
        own = requests.filter { it.sessionId == conversation && !it.isDisplayMirror && !it.isSupervisorHeld },
        plans = needs.filterIsInstance<NeedsYouEntry.Plan>(),
        deciding = needs.filterIsInstance<NeedsYouEntry.Task>().filter { it.key !in askingKeys },
        drafts = trayDrafts(inbox, needs.filterIsInstance<NeedsYouEntry.Message>().map { it.item }),
        groups = needsYouGroups(needs, conversation, groupByOrigin),
    )
}
