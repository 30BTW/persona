package persona.feature.chat

import androidx.annotation.StringRes
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementRegion
import persona.core.moduleapi.project
import persona.core.moduleapi.restoreRegion
import persona.core.moduleapi.visibilityTarget

enum class ConversationHeaderAction(
    placementName: String,
    @StringRes val label: Int,
    val icon: PhIcon,
    val defaultVisibility: UIPlacementVisibility = UIPlacementVisibility.More,
) {
    Overview("session-overview", R.string.chat_overview_title, PersonaIcons.info),
    Files("files", R.string.chat_chrome_files, PersonaIcons.folder),
    NewChat("new-chat", R.string.chat_layout_new_chat, PersonaIcons.compose, UIPlacementVisibility.Pinned),
    Share("share", R.string.chat_agent_share_title, PersonaIcons.share),
    Find("find", R.string.chat_chrome_search, PersonaIcons.search),
    // Same action iOS exposes from the header; Android reads it from the conversation status sheet (#45619).
    ContextDetails("context-details", R.string.chat_context_inspector_open, PersonaIcons.context, UIPlacementVisibility.Hidden),
    Knowledge("knowledge", R.string.chat_layout_knowledge, PersonaIcons.knowledge),
    Rename("rename", R.string.chat_chrome_rename, PersonaIcons.compose),
    Topics("topics", R.string.chat_topics_entry_available, PersonaIcons.conversation, UIPlacementVisibility.Pinned),
    Terminal("terminal", R.string.chat_chrome_terminal, PersonaIcons.terminal),
    // Shipped in the More sheet before they were governed (#45619). The catalog releases them hidden with an
    // Android pre_adoption mount. Until the binding is accepted the native fallback keeps the menu entry.
    Git("git", R.string.chat_chrome_git, PersonaIcons.folder, UIPlacementVisibility.Hidden),
    BackgroundTasks("background-activity", R.string.chat_background_title, PersonaIcons.backgroundTasks, UIPlacementVisibility.Hidden),
    /** The chats of the bot this conversation belongs to; offered in no other one. */
    BotChats("bot-chats", R.string.chat_bot_chats, PersonaIcons.personalAgents, UIPlacementVisibility.Hidden);

    val id = UIPlacementID("core/conversation.$placementName")

    /** Visibility before the Hub accepts the binding; mirrors the catalog pre_adoption mount. */
    internal val nativeVisibility: UIPlacementVisibility
        get() = when (this) {
            Git, BackgroundTasks, ContextDetails -> UIPlacementVisibility.More
            else -> defaultVisibility
        }
}

internal val conversationHeader = UIPlacementRegion(
    UIPlacementRegionID("core/conversation.header"),
    ConversationHeaderAction.entries.mapTo(linkedSetOf()) { it.id },
    nativeVisibility = ConversationHeaderAction.entries.associate { it.id to it.nativeVisibility },
)

/** Both Android window sizes pin New Chat and Topics. Each host supplies the actions it can offer. */
class ConversationHeaderPlacement internal constructor(
    private val snapshot: UIPlacementSnapshot?,
    private val form: UIPlacementFormFactor,
) {
    private val projection = snapshot?.project(conversationHeader, form)
    private val choices = projection?.entries.orEmpty().associate { it.id to it.visibility }

    fun choice(action: ConversationHeaderAction): UIPlacementVisibility = choices[action.id] ?: action.nativeVisibility

    /** Boolean display gate used by non-header hosts such as the conversation status sheet. */
    fun shown(action: ConversationHeaderAction): Boolean = choice(action) != UIPlacementVisibility.Hidden

    fun restore() = snapshot?.restoreRegion(conversationHeader, form)

    fun target(action: ConversationHeaderAction) = snapshot?.visibilityTarget(conversationHeader, form, action.id)

    fun pinned(available: Set<ConversationHeaderAction>, room: Int = 4): Set<ConversationHeaderAction> {
        val byId = available.associateBy { it.id }
        val ordered = projection?.entries.orEmpty().mapNotNull { byId[it.id] } + available
        val candidates = ordered.distinct().filter { choice(it) == UIPlacementVisibility.Pinned }
        return (projection?.applyLimit(candidates, room) ?: candidates.take(room.coerceAtLeast(0))).toSet()
    }

    fun inMore(action: ConversationHeaderAction, pinned: Set<ConversationHeaderAction>): Boolean =
        choice(action) != UIPlacementVisibility.Hidden && action !in pinned
}
