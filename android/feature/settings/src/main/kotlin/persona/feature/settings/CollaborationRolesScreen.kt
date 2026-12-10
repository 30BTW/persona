package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelProfileTierCandidate
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ModelRole
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons

internal fun LazyListScope.collaborationRolesSection(
    state: CollaborationRolesState,
    providers: List<ModelProvider>,
    onOpen: (RoleEditorSession) -> Unit,
    onReload: () -> Unit,
) {
    val view = state.view
    val enabled = !state.loading && !state.working
    item("collaboration-roles") {
        Column(Modifier.testTag("collaboration-roles-card")) {
            JSectionHeader(stringResource(R.string.settings_roles_card_title))
            state.error?.let { problem ->
                JNotice(problem.text(), status = Status.NeedsYou, actionLabel = stringResource(R.string.settings_src_retry), onAction = onReload)
            }
            if (state.loading && view == null) JLoading()
        }
    }
    if (view == null) return
    val (system, dispatch) = view.roles.entries.sortedBy { it.key }.partition { (id, role) -> role.isSystem(id) }
    val atLimit = !view.canAddRole()
    item("dispatch-roles-heading") {
        Column(Modifier.testTag("collaboration-dispatch-roles")) {
            JSectionHeader(stringResource(R.string.settings_roles_dispatch_heading), action = {
                JButton(
                    text = stringResource(R.string.settings_roles_add),
                    onClick = { onOpen(view.openEditor()) },
                    modifier = Modifier.heightIn(min = Tokens.MinTouch.android).testTag("collaboration-role-add"),
                    enabled = enabled && !atLimit,
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.add,
                )
            })
            SettingsCaption(stringResource(R.string.settings_roles_dispatch_description), Modifier.padding(horizontal = rowPadding))
            if (atLimit) {
                SettingsCaption(stringResource(R.string.settings_roles_limit, MODEL_ROLE_LIMIT),
                    Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.s))
            }
        }
    }
    itemsIndexed(dispatch, key = { _, (id, _) -> "role-$id" }) { index, (id, role) ->
        CollaborationRoleItem(id, role, providers, GroupPosition.of(index, dispatch.size), enabled,
            isDefault = view.effectiveDefaultRole == id) { onOpen(view.openEditor(id)) }
    }
    item("system-roles-heading") {
        Column(Modifier.testTag("collaboration-system-roles")) {
            JSectionHeader(stringResource(R.string.settings_roles_system_heading))
            SettingsCaption(stringResource(R.string.settings_roles_system_description), Modifier.padding(horizontal = rowPadding))
        }
    }
    itemsIndexed(system, key = { _, (id, _) -> "role-$id" }) { index, (id, role) ->
        CollaborationRoleItem(id, role, providers, GroupPosition.of(index, system.size), enabled,
            isSystem = true) { onOpen(view.openEditor(id)) }
    }
}

@Composable
private fun CollaborationRoleItem(
    id: String,
    role: ModelRole,
    providers: List<ModelProvider>,
    position: GroupPosition,
    enabled: Boolean,
    isDefault: Boolean = false,
    isSystem: Boolean = false,
    onOpen: () -> Unit,
) {
    val res = LocalResources.current
    val setup = if (role.inherit) stringResource(R.string.settings_roles_inherited_setup)
        else roleBindingSummary(res, role, providers)
    val fallback = role.tier.candidates.drop(1).mapNotNull { roleCandidateSummary(res, it, providers) }
    val fallbackLine = if (!role.inherit && fallback.isNotEmpty())
        stringResource(R.string.settings_roles_fallback_summary, fallback.joinToString(" → ")) else null
    val summary = listOfNotNull(role.tier.description?.takeIf(String::isNotBlank), setup, fallbackLine)
        .joinToString("\n").ifEmpty { null }
    val badge: (@Composable () -> Unit)? = when {
        isSystem -> { { JTag(stringResource(R.string.settings_roles_system_badge)) } }
        isDefault -> { { JTag(stringResource(R.string.settings_roles_default_badge), Modifier.testTag("collaboration-role-effective-default")) } }
        else -> null
    }
    val title = role.tier.displayName?.takeIf { it.isNotBlank() && it != id }?.let { name ->
        stringResource(R.string.settings_roles_handle_name, "@$id", name)
    } ?: "@$id"
    JGroupItem(position) {
        JRow(title, Modifier.testTag("collaboration-role-$id"), subtitle = summary, subtitleLines = 6, titleLines = 2,
            titleAccessory = badge, enabled = enabled, onClick = onOpen)
    }
}

@Composable
internal fun CollaborationRoleEditor(
    editor: RoleEditorSession,
    state: CollaborationRolesState,
    binding: RoleBindingCatalog,
    onSave: (RoleDraft) -> Unit,
    onDelete: () -> Unit,
    onReload: () -> Unit,
    onClose: () -> Unit,
) {
    var draft by remember(editor) { mutableStateOf(RoleDraft.from(editor)) }
    var confirmingDelete by remember(editor) { mutableStateOf(false) }
    val view = state.view ?: return
    val busy = state.loading || state.working
    val conflict = state.error?.id == R.string.settings_roles_conflict || view.revision != editor.revision
    JSheet(
        onDismiss = onClose,
        title = stringResource(if (editor.id == null) R.string.settings_roles_add else R.string.settings_roles_edit),
        scrollable = true,
        dismissible = !busy,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m), modifier = Modifier.testTag("collaboration-role-editor")) {
            if (editor.system) {
                JNotice(stringResource(R.string.settings_roles_system_notice))
            }
            JSectionHeader(stringResource(R.string.settings_roles_identity))
            val handleLabel = stringResource(R.string.settings_roles_handle)
            if (editor.fixedHandle) {
                JGroupItem(GroupPosition.Single) {
                    JRow(handleLabel, Modifier.testTag("collaboration-role-handle"), value = "@${draft.handle}", chevron = false)
                }
            } else {
                JTextField(
                    value = draft.handle,
                    onValueChange = { draft = draft.copy(handle = it) },
                    modifier = Modifier.fillMaxWidth().testTag("collaboration-role-handle"),
                    label = handleLabel,
                    singleLine = true,
                    enabled = !busy,
                )
            }
            JTextField(draft.name, { draft = draft.copy(name = it) }, Modifier.fillMaxWidth(),
                label = stringResource(R.string.settings_roles_name), singleLine = true, enabled = !busy)
            JTextField(draft.description, { draft = draft.copy(description = it) }, Modifier.fillMaxWidth(),
                label = stringResource(R.string.settings_roles_description), maxLines = 4, enabled = !busy, readingContent = true)

            if (draft.canSetDefault(editor)) {
                JGroupItem(GroupPosition.Single) {
                    JSwitchRow(
                        title = stringResource(R.string.settings_roles_set_default),
                        checked = draft.makeDefault,
                        onCheckedChange = { draft = draft.copy(makeDefault = it) },
                        modifier = Modifier.testTag("collaboration-role-set-default"),
                        enabled = !busy && !conflict,
                        titleLines = Int.MAX_VALUE,
                    )
                }
            }

            JSectionHeader(stringResource(R.string.settings_roles_binding))
            if (editor.canInherit) {
                JGroupItem(GroupPosition.Single) {
                    JSwitchRow(stringResource(R.string.settings_roles_inherit), draft.inherit,
                        onCheckedChange = { draft = draft.copy(inherit = it) }, enabled = !busy)
                }
            }
            if (!draft.inherit) RoleCandidateFields(draft, binding, !busy, onChange = { draft = it })

            JTextField(draft.prompt, { draft = draft.copy(prompt = it) }, Modifier.fillMaxWidth(),
                label = stringResource(R.string.settings_roles_prompt), enabled = !busy, readingContent = true)
            if (conflict) {
                JNotice(
                    stringResource(R.string.settings_roles_conflict),
                    status = Status.NeedsYou,
                    actionLabel = stringResource(R.string.settings_roles_reload),
                    onAction = if (busy) null else onReload,
                )
            } else {
                state.error?.let { JInlineStatus(it.text(), tone = InlineTone.Failed) }
            }
            JButton(
                stringResource(R.string.settings_src_save), { onSave(draft) },
                Modifier.fillMaxWidth().testTag("collaboration-role-save"),
                loading = state.working && !confirmingDelete,
                enabled = !busy && !conflict,
            )
            if (editor.canDelete) {
                JButton(stringResource(R.string.settings_roles_delete), { confirmingDelete = true },
                    Modifier.fillMaxWidth().testTag("collaboration-role-delete"),
                    kind = JButtonKind.Destructive, enabled = !busy && !conflict)
            }
            JButton(stringResource(R.string.settings_src_cancel), onClose,
                Modifier.fillMaxWidth().testTag("collaboration-role-cancel"), kind = JButtonKind.Quiet, enabled = !busy)
        }
    }
    if (confirmingDelete && editor.canDelete) {
        val dismiss = { confirmingDelete = false }
        JDialog(
            onDismiss = dismiss,
            title = stringResource(R.string.settings_roles_confirm_delete, "@${editor.id}"),
            confirm = stringResource(R.string.settings_roles_delete) to {
                dismiss()
                onDelete()
            },
            destructive = true,
        )
    }
}

@Composable
private fun RoleCandidateFields(draft: RoleDraft, catalog: RoleBindingCatalog, enabled: Boolean, onChange: (RoleDraft) -> Unit) {
    var showFallbacks by remember { mutableStateOf(false) }
    val candidates = draft.candidates
    fun move(index: Int, offset: Int) = onChange(draft.copy(candidates = candidates.toMutableList().apply {
        add(index + offset, removeAt(index))
    }))
    fun edit(index: Int, value: ModelProfileTierCandidate) =
        onChange(draft.copy(candidates = candidates.mapIndexed { at, candidate -> if (at == index) value else candidate }))
    if (candidates.size > 1) {
        Text(stringResource(R.string.settings_roles_primary_setup), style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
        SettingsCaption(stringResource(R.string.settings_roles_fallback_order))
    }
    RoleBindingFields(candidates.first(), catalog, enabled, onChange = { edit(0, it) })
    if (candidates.size > 1) {
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(R.string.settings_roles_fallbacks, candidates.size - 1),
                Modifier.heightIn(min = Tokens.MinTouch.android).foldToggle(showFallbacks, { showFallbacks = !showFallbacks }),
                trailing = { JIcon(if (showFallbacks) PersonaIcons.collapse else PersonaIcons.expand, null, decorative = true) },
            )
        }
        if (showFallbacks) candidates.drop(1).forEachIndexed { offset, candidate ->
            val index = offset + 1
            key(index) {
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                    Text(
                        stringResource(R.string.settings_roles_fallback, index),
                        Modifier.weight(1f),
                        style = PersonaTheme.type.headline,
                        color = PersonaTheme.palette.ink,
                    )
                    JIconButton(PersonaIcons.queueUp, stringResource(R.string.settings_candidate_up, index),
                        { move(index, -1) }, enabled = enabled && index > 1, raised = false)
                    JIconButton(PersonaIcons.queueDown, stringResource(R.string.settings_candidate_down, index),
                        { move(index, 1) }, enabled = enabled && index < candidates.lastIndex, raised = false)
                    JIconButton(PersonaIcons.delete, stringResource(R.string.settings_candidate_remove, index), {
                        onChange(draft.copy(candidates = candidates.filterIndexed { at, _ -> at != index }))
                    }, enabled = enabled, raised = false)
                }
                RoleBindingFields(candidate, catalog, enabled, onChange = { edit(index, it) })
            }
        }
    }
    JButton(stringResource(R.string.settings_roles_add_fallback), {
        onChange(draft.copy(candidates = candidates + ModelProfileTierCandidate()))
        showFallbacks = true
    }, modifier = Modifier.heightIn(min = Tokens.MinTouch.android),
        kind = JButtonKind.Quiet, size = JButtonSize.Small, icon = PersonaIcons.add,
        enabled = enabled && candidates.size < MAX_ROLE_CANDIDATES)
}
