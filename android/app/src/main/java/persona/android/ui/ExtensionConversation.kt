package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import persona.core.contracts.GroupKeys
import persona.core.contracts.Hello
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ExtensionConversationHost
import persona.core.contracts.api.ExtensionConversationOrigin
import persona.core.contracts.api.ExtensionConversationVisit
import persona.core.designsystem.currentAssistant
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.Navigator
import persona.feature.settings.ExtensionConversationPage
import persona.feature.settings.SettingsServices

/** Supply a real presenter around the shell to opt in. The ordinary page remains available without one. */
internal val LocalExtensionConversationHost = compositionLocalOf<ExtensionConversationHost?> { null }

internal fun ExtensionConversationHost.negotiatedFor(hello: Hello): ExtensionConversationHost? =
    takeIf { "extension_ui_conversation_v1" in hello.features && presentations.isNotEmpty() }

@Composable
internal fun rememberExtensionConversationPage(
    session: ShellSession,
    services: SettingsServices,
    navigator: Navigator,
    route: ExtensionUiRoute,
): ExtensionConversationPage? {
    val presenter = LocalExtensionConversationHost.current ?: return null
    if (services.demo || route.notificationActionToken != null) return null
    val assistant = currentAssistant()
    val roster = assistant.roster ?: return null
    val defaultManager = roster.defaultId.takeIf { it.isNotBlank() } ?: return null
    val manager = route.manager ?: defaultManager
    val owner = roster.manager(manager) ?: return null
    if (!owner.online || owner.hidden || owner.isInstalling || manager != assistant.id) return null
    val origin = ExtensionConversationOrigin(session.identity, manager, route.extensionId, route.uiId)
    val connection = session.connection
    val socket by connection.currentHello.collectAsState()
    val hello = socket ?: return null
    val online by connection.state.collectAsState()
    if (online != ConnectionState.Online || "sessions_lookup" !in hello.hello.features) return null
    val host = presenter.negotiatedFor(hello.hello) ?: return null
    if (!host.available(origin)) return null
    val binding = services.binding ?: return null
    val pairing by binding.collectAsState()
    if (pairing?.identity != origin.account) return null
    val namespace = assistant.group
    if (namespace != session.knowledgeNamespace) return null
    val generation = assistant.choice.generation
    return remember(session, navigator, host, host.presentations, origin, defaultManager, hello, generation, namespace) {
        ExtensionConversationPage(origin, host, ownerCurrent = {
            binding.value?.identity == origin.account && connection.currentHello.value === hello &&
                connection.state.value == ConnectionState.Online && AssistantManagerChoice.current.value.generation == generation &&
                session.groups.groups.value.any { it.selected && it.namespace == namespace }
        }) { visit, key ->
            // verifiedSession re-resolves and checks the exact row before handing back the raw key.
            if (!visit.isCurrent()) return@ExtensionConversationPage false
            val local = GroupKeys.key(key, namespace)
            navigator.navigate(ChatRoute(local.machineId, local.sessionId, ConversationKind.Assistant))
            true
        }
    }
}

/** Only a host reply may supply this evidence. A terminal workspace ID is distinct from an Assistant space. */
internal data class ExtensionSpace(val space: String?, val spaceId: String?) {
    init {
        require(space == null || space.isNotBlank())
        require(spaceId == null || spaceId.isNotBlank())
        require(space != null || spaceId != null)
    }

    fun matches(row: Session): Boolean = row.isSpace && !row.space.isNullOrBlank() &&
        (space == null || row.space == space) && row.spaceId == spaceId
}

/** Shared by embedded history and explicit full-screen navigation. */
internal suspend fun verifiedExtensionConversationKey(
    visit: ExtensionConversationVisit,
    bound: SessionKey,
    namespace: String?,
    defaultManager: String,
    space: ExtensionSpace? = null,
    archived: Boolean = false,
    lookup: suspend (Session) -> Session?,
): SessionKey? {
    if (!visit.isCurrent() || bound.machineId.isBlank() || bound.sessionId.isBlank() ||
        GroupKeys.namespaceOf(bound.machineId) != null) return null
    val key = GroupKeys.key(bound, namespace)
    val row = lookup(Session(key.machineId, key.sessionId)) ?: return null
    currentCoroutineContext().ensureActive()
    if (!visit.isCurrent() || row.key != key || !row.assistant || row.deleted || (!archived && row.archived) ||
        (row.manager ?: defaultManager) != visit.origin.manager) return null
    if (space?.matches(row) ?: !row.isSpace) return key
    return null
}
