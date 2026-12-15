package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.navigation3.runtime.EntryProviderScope
import androidx.navigation3.runtime.NavKey
import kotlin.coroutines.ContinuationInterceptor
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import persona.core.contracts.ArtifactOwnerSessionsRevokeAllResponse
import persona.core.contracts.ArtifactPermanentDeleteResponse
import persona.core.contracts.ArtifactStateExportResult
import persona.core.contracts.ArtifactStateItem
import persona.core.contracts.ArtifactStateListResponse
import persona.core.contracts.ArtifactStateScope
import persona.core.contracts.ArtifactStateScopeTarget
import persona.core.contracts.api.ArtifactsApi
import persona.core.designsystem.LocalIsSidebarRoot
import persona.core.domain.artifacts.ArtifactOriginSecurity
import persona.core.domain.artifacts.ArtifactsAvailabilityStore
import persona.core.hub.HttpArtifactsApi
import persona.core.hub.OkHttpHubConnection
import persona.core.navigation.Navigator
import persona.core.navigation.PublishedPagesRoute
import persona.feature.assistant.artifacts.PublishedPagesScreen
import persona.feature.chat.ArtifactsChatHost
import persona.feature.chat.LocalArtifactsChatHost

/** Ambient Web Publishing availability store for the active Hub pairing. */
internal val LocalArtifactsAvailability = staticCompositionLocalOf<ArtifactsAvailabilityStore?> { null }

/**
 * Provides Hub-scoped [ArtifactsAvailabilityStore] (`GET /api/v1/artifacts/config`) so the sidebar
 * shows Published Pages only when configured (`enabled == true`) and hides cleanly on older Hubs.
 */
@Composable
internal fun PublishedPagesHost(
    session: ShellSession,
    content: @Composable () -> Unit,
) {
    val compositionScope = rememberCoroutineScope()
    val api = session.artifactsApi.takeUnless { session.demo != null }
    val hostScope = remember(session.identity, api) {
        val dispatcher = compositionScope.coroutineContext[ContinuationInterceptor] ?: Dispatchers.Main.immediate
        CoroutineScope(SupervisorJob(compositionScope.coroutineContext[Job]) + dispatcher)
    }
    DisposableEffect(hostScope) {
        onDispose { hostScope.cancel() }
    }
    val availability = remember(hostScope, api, session.connection) {
        ArtifactsAvailabilityStore(api = api, connection = session.connection, scope = hostScope)
    }
    val availabilityState by availability.state.collectAsStateWithLifecycle()
    val hubOriginsProvider = remember(session) {
        {
            session.hubAddresses().mapNotNull { ArtifactOriginSecurity.normalizeOrigin(it) }.toSet()
        }
    }
    val chatHost = remember(api, session.identity, hubOriginsProvider, availabilityState.publicOrigin) {
        api?.let {
            ArtifactsChatHost(
                api = it,
                hubOrigins = hubOriginsProvider,
                hubScopePath = session.identity,
                publishingOrigin = availabilityState.publicOrigin,
            )
        }
    }
    CompositionLocalProvider(
        LocalArtifactsAvailability provides availability,
        LocalArtifactsChatHost provides chatHost,
        content = content,
    )
}

/** Registers [PublishedPagesRoute] cleanly outside `PersonaShell`'s body. */
internal fun EntryProviderScope<NavKey>.shellPublishedPagesEntry(
    navigator: Navigator,
    session: ShellSession,
) {
    entry<PublishedPagesRoute> {
        val onBack = if (LocalIsSidebarRoot.current) null else navigator::back
        val hubOriginsProvider = remember(session) {
            {
                session.hubAddresses().mapNotNull { ArtifactOriginSecurity.normalizeOrigin(it) }.toSet()
            }
        }
        val effectiveApi = remember(session.artifactsApi, session.demo, session.connection, session.savedPromptsConnection) {
            val base = session.artifactsApi.takeUnless { session.demo != null }
            val rawConn = session.savedPromptsConnection ?: (session.connection as? OkHttpHubConnection)
            if (base == null || base is HttpArtifactsApi || rawConn == null) {
                base
            } else {
                val direct = HttpArtifactsApi(rawConn)
                object : ArtifactsApi by base {
                    override suspend fun revokeAllOwnerSessions(): ArtifactOwnerSessionsRevokeAllResponse =
                        direct.revokeAllOwnerSessions()

                    override suspend fun permanentDeleteArtifact(
                        id: String,
                        expectedRevision: Long,
                    ): ArtifactPermanentDeleteResponse = direct.permanentDeleteArtifact(id, expectedRevision)

                    override suspend fun listArtifactState(
                        id: String,
                        scope: ArtifactStateScope,
                        prefix: String?,
                        limit: Int?,
                        cursor: String?,
                        includeValues: Boolean,
                    ): ArtifactStateListResponse =
                        direct.listArtifactState(id, scope, prefix, limit, cursor, includeValues)

                    override suspend fun getArtifactStateItem(
                        id: String,
                        scope: ArtifactStateScope,
                        key: String,
                    ): ArtifactStateItem = direct.getArtifactStateItem(id, scope, key)

                    override suspend fun deleteArtifactStateItem(
                        id: String,
                        scope: ArtifactStateScope,
                        key: String,
                        ifMatchRevision: Long?,
                    ): Boolean = direct.deleteArtifactStateItem(id, scope, key, ifMatchRevision)

                    override suspend fun clearArtifactState(
                        id: String,
                        scope: ArtifactStateScopeTarget,
                    ): Int = direct.clearArtifactState(id, scope)

                    override suspend fun exportArtifactState(
                        id: String,
                        scope: ArtifactStateScopeTarget,
                    ): ArtifactStateExportResult = direct.exportArtifactState(id, scope)
                }
            }
        }
        PublishedPagesScreen(
            api = effectiveApi,
            hubOrigins = hubOriginsProvider,
            onBack = onBack,
        )
    }
}
