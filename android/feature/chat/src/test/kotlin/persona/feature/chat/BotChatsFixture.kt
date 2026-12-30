package persona.feature.chat

import java.io.IOException
import java.time.Instant
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.MutableStateFlow
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatStart
import persona.core.contracts.api.BotChatUnresolved
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.BotTarget
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility

internal val helper = AgentBot("bot_orca-example:endpoint", "Helper", "box", sessionId = "home1", agent = "claude", status = AgentBotStatus.NeedsYou, needsYou = 1,
    botId = "b-1", chatsAvailable = true, waiting = listOf(BotQuestion("q1", "side1", "Paint", "Choose a color?")))

internal fun helperChats(now: Instant): List<BotChat> {
    fun ago(minutes: Long) = now.minusSeconds(minutes * 60).toEpochMilli()
    return listOf(
        BotChat("c1", "home1", "Helper", home = true, lastActiveMs = ago(12)),
        BotChat("c2", "side1", "Paint", lastActiveMs = ago(1)),
        BotChat("c3", "side2", "Compare the two sources and list every difference", lastActiveMs = ago(60 * 26)),
        BotChat("c4", "run1", "Look around", automatic = true, lastActiveMs = ago(30)),
        BotChat("c5", "run2", "Tidy up", automatic = true, lastActiveMs = ago(90)),
        BotChat("c6", title = "Sketch", closed = true, canOpen = true, lastActiveMs = ago(60 * 24 * 3)),
        BotChat("c7", title = "Old notes", closed = true, lastActiveMs = ago(60 * 24 * 9)),
    )
}

internal class FakeAgentBots(vararg bots: AgentBot) : AgentBots {
    override val bots = MutableStateFlow(bots.toList())
    override val reopening = MutableStateFlow(emptySet<SessionKey>())
    var following = 0
    override suspend fun follow() { following++; try { awaitCancellation() } finally { following-- } }
}

/** The repository's promise in small: one id per start until it is accepted, and one chat per id. */
internal class FakeBotChats(chats: List<BotChat> = emptyList(), var canCreate: Boolean = true) : BotChats {
    var chats = chats
    var lists = 0
    var creates = 0
    var started = 0
    val opened = mutableListOf<String>()
    var pending = false
    var unresolved = false
    /** What the next answer waits for; null answers at once. */
    var gate: CompletableDeferred<Unit>? = null
    var failure: Exception? = null
    var listFailure: Exception? = null
    override suspend fun list(target: BotTarget): BotChatList { lists++; listFailure?.let { throw it }; return BotChatList(target, chats, canCreate) }
    override suspend fun open(target: BotTarget, chat: BotChat): SessionKey {
        chat.sessionId?.let { return SessionKey(target.machineId, it) }
        opened += chat.chatId
        gate?.await(); failure?.let { throw it }
        return SessionKey(target.machineId, "opened-${chat.chatId}")
    }
    override suspend fun create(target: BotTarget): SessionKey {
        creates++
        if (unresolved) throw BotChatUnresolved()
        val firstAttempt = !pending
        if (firstAttempt) { pending = true; started++ }
        gate?.await()
        failure?.let {
            val status = (it as? HubCodedFailure)?.status
            if (firstAttempt && status in listOf(400, 403, 404)) pending = false
            if (status != 409) throw it
            pending = false; unresolved = true
            throw BotChatUnresolved(it)
        }
        return SessionKey(target.machineId, "made-$started")
    }
    override suspend fun earlier(target: BotTarget) = if (unresolved) BotChatStart.Unresolved else BotChatStart.Unconfirmed.takeIf { pending }
    override suspend fun accepted(target: BotTarget) { pending = false; unresolved = false }
}

/** The hub's layout with Bot chats as the user chose it, everything else as released. */
internal fun botChatsLayout(visibility: UIPlacementVisibility = UIPlacementVisibility.More): MutableStateFlow<UIPlacementEditorState> {
    val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), UIPlacementRegionID("core/conversation.header"),
        ConversationHeaderAction.entries.map { UIPlacementEntry(it.id, visibility = if (it == ConversationHeaderAction.BotChats) visibility else it.defaultVisibility,
            binding = UIPlacementBinding(hosts = listOf("android"))) }))
    return MutableStateFlow(UIPlacementEditorState(UIPlacementSnapshot(UIPlacementLayout(baseline = baseline), UIPlacementRecommendation(baseline = baseline)),
        access = UIPlacementAccess.Ready))
}

internal class Refused(override val status: Int, override val code: String? = null) : IOException("refused"), HubCodedFailure
