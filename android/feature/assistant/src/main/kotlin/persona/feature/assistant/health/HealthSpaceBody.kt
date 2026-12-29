package persona.feature.assistant.health

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.Session
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.pagePadding
import persona.feature.assistant.R
import persona.feature.assistant.SpaceHistory

/**
 * Standalone Health space body hosted under the UI-governance `page_root` (`health/`, #41744).
 *
 * Keeps past Health conversations readable even when `module.health` is disabled or disconnected, and
 * surfaces permanent host-owned read-only Health history & NDJSON export. The switch to the official
 * Health extension home (`health/home`) is owned by the sidebar/entry routing in `AssistantScreen`; the
 * legacy body stays mounted as the automatic fallback for older/unmigrated Managers.
 *
 * Host-governed row composables stay in `AssistantScreen.kt` and are passed through [chatRow].
 */
@Composable
internal fun HealthSpaceBody(
    chats: List<Session>?,
    mode: HealthEntryRouteMode,
    demo: Boolean,
    hubScope: String,
    defaultManager: String?,
    historyApi: HealthReadOnlyHistoryApi?,
    unsupportedHistoryScopes: MutableSet<String> = remember(historyApi) { mutableSetOf() },
    contentPadding: PaddingValues,
    chatRow: @Composable (index: Int, total: Int, session: Session) -> Unit,
) {
    val history = remember(chats) { SpaceHistory.conversations(chats.orEmpty()) }
    val recordsBindings = rememberHealthReadOnlyHistoryBindings(
        api = if (demo) null else historyApi,
        hubScope = hubScope,
        manager = null,
        defaultManager = defaultManager,
        unsupportedScopes = unsupportedHistoryScopes,
    )
    LazyColumn(
        modifier = Modifier
            .fillMaxSize()
            .testTag("health-space-body"),
        contentPadding = PaddingValues(
            start = pagePadding,
            end = pagePadding,
            top = contentPadding.calculateTopPadding() + Tokens.Space.l,
            bottom = contentPadding.calculateBottomPadding() + Tokens.Space.xl,
        ),
    ) {
        item(key = "health-lead") {
            Column(
                modifier = Modifier.padding(vertical = Tokens.Space.l),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
            ) {
                Text(
                    text = stringResource(R.string.assistant_health_title),
                    style = PersonaTheme.type.largeTitle,
                    color = PersonaTheme.palette.ink,
                )
                Text(
                    text = stringResource(R.string.assistant_health_lead),
                    style = PersonaTheme.type.voice,
                    color = PersonaTheme.palette.ink2,
                )
            }
        }
        if (mode == HealthEntryRouteMode.ReadOnlyHistory && !demo) {
            item(key = "health-readonly-banner") {
                JNotice(
                    text = stringResource(R.string.assistant_health_readonly_banner_body),
                    modifier = Modifier
                        .padding(bottom = Tokens.Space.m)
                        .testTag("health-readonly-banner"),
                    title = stringResource(R.string.assistant_health_readonly_banner_title),
                    status = Status.Unknown,
                    icon = PersonaIcons.info,
                )
            }
        }
        if (history.isNotEmpty()) {
            item(key = "health-history") {
                JSectionHeader(stringResource(R.string.assistant_health_history), count = history.size)
            }
        }
        itemsIndexed(history, key = { _, session -> "health/" + session.key.path }) { index, session ->
            chatRow(index, history.size, session)
        }
        if (recordsBindings != null && !recordsBindings.state.unsupported) {
            healthReadOnlyHistoryItems(recordsBindings)
        }
    }
}
