package persona.feature.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.moduleapi.UIPlacementFormFactor
import persona.feature.chat.ConversationSearchPlacement
import persona.feature.chat.R as ChatStrings

@Composable
internal fun ConversationSearchPlacementSettings(editor: UIPlacementEditor) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact
    val preview = state.snapshot
    val visibility = remember(preview, form) { ConversationSearchPlacement.visibility(preview, form) }
    val target = remember(preview, form) { ConversationSearchPlacement.target(preview, form) }
    val scope = rememberCoroutineScope()
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val editable = state.access == UIPlacementAccess.Ready && target != null && !saving

    fun save(choice: UIPlacementVisibility?) {
        if (!editable || saving || preview == null || target == null) return
        saving = true
        result = null
        scope.launch {
            try {
                result = editor.edit(preview, target.change(choice))
            } finally {
                saving = false
            }
        }
    }

    Column {
        JSectionHeader(stringResource(ChatStrings.string.chat_search_title))
        Text(
            stringResource(if (form == UIPlacementFormFactor.Regular) R.string.settings_search_layout_regular else R.string.settings_search_layout_compact),
            style = PersonaTheme.type.callout,
            color = PersonaTheme.palette.ink2,
        )
        Spacer(Modifier.height(Tokens.Space.s))
        Column(Modifier.selectableGroup()) {
            UIPlacementVisibility.ALL.forEachIndexed { index, choice ->
                val selected = visibility.choice == choice
                JGroupItem(GroupPosition.of(index, UIPlacementVisibility.ALL.size)) {
                    JRow(
                        title = stringResource(when (choice) {
                            UIPlacementVisibility.Pinned -> R.string.settings_search_layout_pinned
                            UIPlacementVisibility.More -> R.string.settings_search_layout_more
                            UIPlacementVisibility.Hidden -> R.string.settings_search_layout_hidden
                            is UIPlacementVisibility.Unknown -> error("Unrecognized visibility choice")
                        }),
                        modifier = Modifier.semantics { this.selected = selected },
                        selected = selected,
                        enabled = editable,
                        role = Role.RadioButton,
                        chevron = false,
                        trailing = if (selected) ({ JIcon(PersonaIcons.done, null, tint = PersonaTheme.palette.accent) }) else null,
                        onClick = { if (!selected) save(choice) },
                    )
                }
            }
        }
        Spacer(Modifier.height(Tokens.Space.s))
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(R.string.settings_search_layout_restore),
                enabled = editable && target?.hasOverride == true,
                chevron = false,
                onClick = { save(null) },
            )
        }
        val status = when {
            saving || state.access == UIPlacementAccess.Saving -> R.string.settings_search_layout_saving
            state.access == UIPlacementAccess.Loading -> R.string.settings_search_layout_loading
            state.access == UIPlacementAccess.Unsupported -> R.string.settings_search_layout_unsupported
            state.access == UIPlacementAccess.ReadOnly -> R.string.settings_search_layout_read_only
            state.access == UIPlacementAccess.Unavailable -> R.string.settings_search_layout_unavailable
            target == null -> R.string.settings_search_layout_unsupported
            result == UIPlacementEditResult.Conflict -> R.string.settings_search_layout_conflict
            result == UIPlacementEditResult.Failed -> R.string.settings_search_layout_failed
            visibility.choice != visibility.effective -> R.string.settings_search_layout_top_bar_full
            else -> null
        }
        if (status != null) {
            Spacer(Modifier.height(Tokens.Space.s))
            val feedback = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
            if (status == R.string.settings_search_layout_unavailable) {
                JNotice(stringResource(status), feedback, status = Status.Offline,
                    actionLabel = stringResource(R.string.settings_retry_read), onAction = editor::refresh)
            } else {
                Text(stringResource(status), feedback, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
        }
    }
}
