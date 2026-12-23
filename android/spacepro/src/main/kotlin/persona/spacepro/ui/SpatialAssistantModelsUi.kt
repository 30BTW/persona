package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ReadinessStep
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.domain.models.PersonaModelPanel
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantModelsErrorKind
import persona.spacepro.state.SpatialAssistantModelsModel
import persona.spacepro.state.SpatialAssistantModelsNoticeKind
import persona.spacepro.state.SpatialAssistantModelsState
import persona.spacepro.state.SpatialAssistantModelsTab
import persona.spacepro.state.SpatialModelRoleDraft
import persona.spacepro.state.SpatialModelsScopeToken
import persona.spacepro.state.SpatialPendingSwitch
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Generation-fenced callbacks for Wave 43 Assistant Model Picker, Collaboration Model Roles & Readiness Probe. */
class AssistantModelsActions(
    val onSyncScope: (expectedHubGen: Long) -> Unit = {},
    val onRefresh: (expectedHubGen: Long, refreshLaunchers: Boolean) -> Unit,
    val onSelectLauncher: (launcherName: String, refresh: Boolean, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onApplyModelPick: (launcher: String, model: String?, effort: String?, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onConfirmPendingSwitch: (expectedOperationId: String?, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onCancelPendingSwitch: (expectedOperationId: String?, expectedHubGen: Long) -> Unit,
    val onToggleModelPickPinned: (pinned: Boolean, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onClearModelPick: (expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onRestoreLastGood: (expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onSaveModelRole: (existingId: String?, draft: SpatialModelRoleDraft, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onDeleteModelRole: (
        roleId: String,
        expectedRevision: Long?,
        expectedScope: SpatialModelsScopeToken?,
        expectedHubGen: Long,
    ) -> Unit,
    val onProbeReadiness: (expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onSetReadinessDismissed: (dismissed: Boolean, expectedScope: SpatialModelsScopeToken?, expectedHubGen: Long) -> Unit,
    val onDismissFeedback: (expectedHubGen: Long) -> Unit,
)

private enum class ModelsPillTone {
    Primary,
    Neutral,
    DangerSubtle,
    DangerSolid,
}

@Composable
private fun ModelsActionPill(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: ModelsPillTone = ModelsPillTone.Neutral,
    isSelected: Boolean = false,
    compact: Boolean = false,
    singleLine: Boolean = true,
    // R36-P2-15: Enforce SpatialTokens hit-target minimums (>= 56 dp compact / 60 dp standard) across all Models controls.
    minHeight: Dp = if (compact) SpatialTokens.CompactHitMin else SpatialTokens.HitMin,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val bgColor = when (tone) {
        ModelsPillTone.Primary -> palette.accentFill
        ModelsPillTone.Neutral -> if (isSelected) palette.selectedSurface else palette.controlFill
        ModelsPillTone.DangerSubtle -> palette.dangerContainer
        ModelsPillTone.DangerSolid -> palette.dangerAccent
    }
    val fgColor = when (tone) {
        ModelsPillTone.Primary -> palette.onAccent
        ModelsPillTone.Neutral -> if (isSelected) palette.strongAccentInk else palette.primaryInk
        ModelsPillTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
        ModelsPillTone.DangerSolid -> Color.White
    }
    val borderColor = when (tone) {
        ModelsPillTone.Primary -> palette.accentFill.copy(alpha = 0.85f)
        ModelsPillTone.Neutral -> if (isSelected) palette.accent else palette.subtleBorder
        ModelsPillTone.DangerSubtle -> palette.dangerAccent.copy(alpha = 0.42f)
        ModelsPillTone.DangerSolid -> palette.dangerAccent
    }
    Box(
        modifier = modifier
            .defaultMinSize(minWidth = maxOf(44.dp, minHeight), minHeight = minHeight)
            .clip(shape)
            .alpha(if (enabled) 1f else 0.45f)
            .background(bgColor)
            .border(1.dp, borderColor, shape)
            .spatialAdaptiveHover(SpatialTokens.ControlRadius)
            .semantics { selected = isSelected }
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = if (compact) 12.dp else 14.dp, vertical = if (compact) 8.dp else 10.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = if (compact) {
                spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold)
            } else {
                spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold)
            },
            color = fgColor,
            maxLines = if (singleLine) 1 else Int.MAX_VALUE,
            overflow = if (singleLine) TextOverflow.Ellipsis else TextOverflow.Clip,
        )
    }
}

@Composable
private fun ModelsBadgePill(
    text: String,
    containerColor: Color,
    contentColor: Color,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(containerColor)
            .padding(horizontal = 8.dp, vertical = 3.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = text,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = contentColor,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
internal fun SpatialAssistantModelsSection(
    state: SpatialUiState,
    actions: AssistantModelsActions,
    modifier: Modifier = Modifier,
) {
    val hubGen = state.machineTelemetry.hubGeneration
    val modelsState = state.assistantModels
    val isDemo = state.workspaceMode == WorkspaceMode.Demo
    val activeSession = state.activeAssistantSession
    val activeManager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
    val isMainSession = activeSession == null ||
        (!state.mainAssistantSessionId.isNullOrBlank() && activeSession.sessionId == state.mainAssistantSessionId)

    var expanded by remember(hubGen) { mutableStateOf(false) }
    var activeTab by remember(hubGen) { mutableStateOf(SpatialAssistantModelsTab.ModelPicker) }

    // Hoist all model-picker & role drafts above tab switching so navigating tabs never discards edits.
    // P1-3 & P2-5: Include BOTH loadedManager AND loadedPinnedManager so default-manager switches & session
    // reassignments preserving SessionKey never leak drafts or delete confirmations across managers!
    val effectiveLoadedManagerKey = modelsState.loadedManager to modelsState.loadedPinnedManager
    val scopeToken = SpatialModelsScopeToken(
        manager = modelsState.loadedManager,
        pinnedManager = modelsState.loadedPinnedManager,
        sessionKey = modelsState.loadedSessionKey,
    )
    var draftManagerKey by remember(hubGen) { mutableStateOf(effectiveLoadedManagerKey) }
    var draftModelId by remember(hubGen, activeManager, modelsState.loadedPinnedManager, activeSession?.key) {
        mutableStateOf(SpatialAssistantModelsModel.sanitizeEditableField(activeSession?.modelPick?.model))
    }
    var draftEffort by remember(hubGen, activeManager, modelsState.loadedPinnedManager, activeSession?.key) {
        mutableStateOf(SpatialAssistantModelsModel.sanitizeEditableField(activeSession?.modelPick?.effort))
    }
    var customModelInput by remember(hubGen, activeManager, modelsState.loadedPinnedManager, activeSession?.key) {
        mutableStateOf("")
    }
    var userEditedModelDraft by remember(
        hubGen,
        activeManager,
        modelsState.loadedPinnedManager,
        activeSession?.key,
        modelsState.selectedLauncherName,
    ) {
        mutableStateOf(false)
    }
    var editingRoleId by remember(hubGen) { mutableStateOf<String?>(null) }
    var editRoleDraft by remember(hubGen) { mutableStateOf(SpatialModelRoleDraft()) }
    var createRoleExpanded by remember(hubGen) { mutableStateOf(false) }
    var createRoleDraft by remember(hubGen) { mutableStateOf(SpatialModelRoleDraft()) }
    var lastSavedRoleWasCreate by remember(hubGen) { mutableStateOf(false) }
    var confirmingDeleteRole by remember(hubGen, effectiveLoadedManagerKey, activeSession?.key, modelsState.loadedSessionKey) {
        mutableStateOf<Pair<String, Long>?>(null)
    }

    val createDraftHasEdits = createRoleDraft.copy(baseRevision = null) != SpatialModelRoleDraft()
    val hasDirtyRoleDraft = editingRoleId != null || createRoleExpanded || createDraftHasEdits
    val roleManagerMismatched = draftManagerKey != effectiveLoadedManagerKey

    LaunchedEffect(effectiveLoadedManagerKey, hasDirtyRoleDraft) {
        if (effectiveLoadedManagerKey != draftManagerKey) {
            confirmingDeleteRole = null
            if (!hasDirtyRoleDraft) {
                draftManagerKey = effectiveLoadedManagerKey
            }
        }
    }

    LaunchedEffect(
        modelsState.selectedLauncherName,
        modelsState.selectedLauncherModels,
        modelsState.launcherModelsLoading,
        state.hubFeatures,
        activeManager,
        modelsState.loadedPinnedManager,
        activeSession?.key,
        activeSession?.modelPick?.launcher,
        activeSession?.modelPick?.model,
        activeSession?.modelPick?.effort,
        userEditedModelDraft,
    ) {
        if (userEditedModelDraft) return@LaunchedEffect
        val currentPick = activeSession?.modelPick
        if (currentPick != null && currentPick.launcher == modelsState.selectedLauncherName) {
            val offeredModels = modelsState.selectedLauncherModels?.models.orEmpty().filter {
                SpatialAssistantModelsModel.isValidModelId(it.id)
            }
            val selectedLauncherAgent = modelsState.launcherList?.launchers
                ?.firstOrNull { it.name == modelsState.selectedLauncherName }
                ?.agentType
            val allowTyped = SpatialAssistantModelsModel.allowsTypedModel(
                state.hubFeatures,
                modelsState.selectedLauncherModels,
                isDemo,
                launcherName = modelsState.selectedLauncherName,
                launcherAgent = selectedLauncherAgent,
            )
            val (nextDraftModel, nextCustomInput) = SpatialAssistantModelsModel.resolveInitialModelDraft(
                savedModel = currentPick.model,
                offeredModels = offeredModels,
                allowTypedModels = allowTyped,
                catalogLoading = modelsState.launcherModelsLoading,
            )
            draftModelId = nextDraftModel
            customModelInput = nextCustomInput
            // R18-P2-8: Restore implied effort for folded effort-suffixed aliases (matching PersonaModelPanel.kt:421).
            draftEffort = SpatialAssistantModelsModel.resolveInitialEffortDraft(
                savedModel = currentPick.model,
                savedEffort = currentPick.effort,
                offeredModels = offeredModels,
            )
        } else {
            draftModelId = ""
            draftEffort = ""
            customModelInput = ""
        }
    }

    LaunchedEffect(modelsState.feedbackNonce, modelsState.feedbackKind) {
        when (modelsState.feedbackKind) {
            SpatialAssistantModelsNoticeKind.RoleSaved -> {
                // P2-7: Saving an existing role must NOT silently discard an unrelated retained creation draft!
                if (lastSavedRoleWasCreate) {
                    createRoleDraft = SpatialModelRoleDraft()
                    createRoleExpanded = false
                } else {
                    editingRoleId = null
                }
            }
            SpatialAssistantModelsNoticeKind.RoleDeleted -> {
                confirmingDeleteRole = null
            }
            SpatialAssistantModelsNoticeKind.ModelPickSaved,
            SpatialAssistantModelsNoticeKind.ModelPickCleared,
            SpatialAssistantModelsNoticeKind.LastGoodRestored,
            SpatialAssistantModelsNoticeKind.SwitchSubmitted,
            -> {
                userEditedModelDraft = false
            }
            else -> Unit
        }
    }

    // R18-P2-12: Preserve editingRoleId & entered fields across transient rolesView=null reload failures!
    LaunchedEffect(modelsState.rolesView, modelsState.rolesSupported, modelsState.rolesForbidden, roleManagerMismatched) {
        if (!roleManagerMismatched) {
            val view = modelsState.rolesView
            editingRoleId = SpatialAssistantModelsModel.resolveRoleEditIdAfterViewChange(
                editingRoleId = editingRoleId,
                rolesView = view,
                rolesSupported = modelsState.rolesSupported,
                rolesForbidden = modelsState.rolesForbidden,
            )
            val pendingDelete = confirmingDeleteRole
            if (pendingDelete != null && (view == null || pendingDelete.first !in view.roles.keys || view.revision != pendingDelete.second)) {
                confirmingDeleteRole = null
            }
        }
    }

    val loadedMachinePresenceAndOwner = remember(state.machines, modelsState.loadedMachineId) {
        modelsState.loadedMachineId?.let { id ->
            val m = state.machines.firstOrNull { it.id == id }
            (m != null) to m?.manager
        }
    }
    val activeSessionMachinePresenceAndOwner = remember(state.machines, activeSession?.machineId) {
        activeSession?.machineId?.takeIf(String::isNotBlank)?.let { id ->
            val m = state.machines.firstOrNull { it.id == id }
            (m != null) to m?.manager
        }
    }
    LaunchedEffect(
        expanded,
        hubGen,
        activeManager,
        activeSession?.key,
        activeSession?.permissionMode,
        isMainSession,
        state.observedDefaultManagerGen,
        state.observedDefaultManagerId,
        state.observedDefaultManagerEpoch,
        loadedMachinePresenceAndOwner,
        activeSessionMachinePresenceAndOwner,
    ) {
        if (expanded) {
            actions.onSyncScope(hubGen)
        }
    }

    val currentSetup = remember(activeSession, isMainSession, state.hubFeatures, isDemo, modelsState.launcherList) {
        SpatialAssistantModelsModel.resolveCurrentSetup(
            session = activeSession,
            isMain = isMainSession,
            hubFeatures = state.hubFeatures,
            demoMode = isDemo,
            launcherList = modelsState.launcherList,
        )
    }

    val sharedDefaultObsolete = activeManager == null &&
        state.observedDefaultManagerGen == hubGen &&
        (modelsState.loadedPinnedManager != state.observedDefaultManagerId ||
            modelsState.loadedPinnedManagerEpoch != state.observedDefaultManagerEpoch)
    val activeSessionMachineContradicted = !isDemo && run {
        val activeSessionMachineId = activeSession?.machineId?.takeIf(String::isNotBlank)
        if (activeSessionMachineId == null) {
            false
        } else {
            val effectiveLoadedManager = activeManager ?: modelsState.loadedPinnedManager
            val isDefaultEffective = activeManager == null ||
                (state.observedDefaultManagerGen == hubGen && effectiveLoadedManager == state.observedDefaultManagerId)
            val rosterMachine = state.machines.firstOrNull { it.id == activeSessionMachineId }
            val owner = SpatialAssistantModelsModel.normalizeManager(rosterMachine?.manager)
            rosterMachine != null && if (effectiveLoadedManager != null) {
                owner != effectiveLoadedManager && !(isDefaultEffective && owner == null)
            } else {
                owner != null
            }
        }
    }
    val loadedMachineContradicted = !isDemo && modelsState.loaded && run {
        val effectiveLoadedManager = activeManager ?: modelsState.loadedPinnedManager
        val isDefaultEffective = activeManager == null ||
            (state.observedDefaultManagerGen == hubGen && effectiveLoadedManager == state.observedDefaultManagerId)
        val activeSessionMachineId = activeSession?.machineId?.takeIf(String::isNotBlank)
        if (activeSessionMachineId != null) {
            if (activeSessionMachineContradicted) modelsState.loadedMachineId != null else modelsState.loadedMachineId != activeSessionMachineId
        } else {
            val cachedId = modelsState.loadedMachineId?.takeIf(String::isNotBlank)
            if (cachedId == null) {
                false
            } else {
                val rosterMachine = state.machines.firstOrNull { it.id == cachedId }
                val owner = SpatialAssistantModelsModel.normalizeManager(rosterMachine?.manager)
                rosterMachine == null || if (effectiveLoadedManager != null) {
                    owner != effectiveLoadedManager && !(isDefaultEffective && owner == null)
                } else {
                    owner != null
                }
            }
        }
    }
    val scopeMismatched = !modelsState.loaded ||
        modelsState.loadedManager != activeManager ||
        modelsState.loadedSessionKey != activeSession?.key ||
        modelsState.loadedIsMainSession != isMainSession ||
        sharedDefaultObsolete ||
        loadedMachineContradicted
    val roleCount = if (scopeMismatched) 0 else (modelsState.rolesView?.roles?.size ?: 0)
    val summary = when {
        modelsState.loading && scopeMismatched -> stringResource(R.string.spacepro_models_loading)
        scopeMismatched -> stringResource(R.string.spacepro_models_summary_tap)
        else -> {
            val rawProvider = modelsState.launcherList?.launchers
                ?.firstOrNull { it.name == currentSetup.provider }
                ?.title
                ?: currentSetup.provider
            val (providerLabel, modelLabel) = SpatialAssistantModelsModel.formatCollapsedSetupLabels(
                rawProvider = rawProvider,
                rawModel = currentSetup.model,
                defaultProviderLabel = stringResource(R.string.spacepro_models_default_short),
                defaultModelLabel = stringResource(R.string.spacepro_models_launcher_default),
            )
            stringResource(R.string.spacepro_models_summary_fmt, providerLabel, modelLabel, roleCount)
        }
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_models_section_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        Column(
            modifier = modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val controlsBusy = modelsState.busy || modelsState.loading
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Row(
                    modifier = Modifier
                        .weight(1f)
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    SpatialAssistantModelsTab.entries.forEach { tab ->
                        val selected = activeTab == tab
                        val label = when (tab) {
                            SpatialAssistantModelsTab.ModelPicker ->
                                stringResource(R.string.spacepro_models_tab_picker)
                            SpatialAssistantModelsTab.ModelRoles ->
                                stringResource(
                                    R.string.spacepro_models_tab_roles,
                                    roleCount,
                                )
                            SpatialAssistantModelsTab.Readiness ->
                                stringResource(R.string.spacepro_models_tab_readiness)
                        }
                        ModelsActionPill(
                            label = label,
                            onClick = { activeTab = tab },
                            tone = if (selected) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = selected,
                            compact = true,
                        )
                    }
                }
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { actions.onRefresh(hubGen, true) },
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }

            if (modelsState.feedbackKind != null || modelsState.feedbackErrorKind != null) {
                ModelsFeedbackBanner(
                    notice = modelsState.feedbackKind,
                    error = modelsState.feedbackErrorKind,
                    detail = modelsState.feedbackDetail,
                    onDismiss = { actions.onDismissFeedback(hubGen) },
                )
            }

            // P2-6: Do not display B's conversation title alongside A's cached launchers/last-good while B loads!
            if (scopeMismatched) {
                Text(
                    text = stringResource(
                        if (modelsState.loading) R.string.spacepro_models_loading else R.string.spacepro_models_summary_tap,
                    ),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                return@Column
            }

            when (activeTab) {
                SpatialAssistantModelsTab.ModelPicker -> ModelPickerTabBody(
                    hubGen = hubGen,
                    state = state,
                    modelsState = modelsState,
                    currentSetup = currentSetup,
                    isDemo = isDemo,
                    controlsBusy = controlsBusy,
                    activeSessionMachineContradicted = activeSessionMachineContradicted,
                    draftModelId = draftModelId,
                    draftEffort = draftEffort,
                    customModelInput = customModelInput,
                    onDraftModelIdChange = {
                        userEditedModelDraft = true
                        draftModelId = SpatialAssistantModelsModel.sanitizeEditableField(it)
                        customModelInput = ""
                    },
                    onDraftEffortChange = {
                        userEditedModelDraft = true
                        draftEffort = SpatialAssistantModelsModel.sanitizeEditableField(it)
                    },
                    onCustomModelInputChange = {
                        userEditedModelDraft = true
                        customModelInput = SpatialAssistantModelsModel.sanitizeEditableField(it)
                    },
                    scopeToken = scopeToken,
                    actions = actions,
                )
                SpatialAssistantModelsTab.ModelRoles -> ModelRolesTabBody(
                    hubGen = hubGen,
                    modelsState = modelsState,
                    controlsBusy = controlsBusy,
                    managerMismatched = roleManagerMismatched,
                    editingRoleId = editingRoleId,
                    editRoleDraft = editRoleDraft,
                    createRoleExpanded = createRoleExpanded,
                    createRoleDraft = createRoleDraft,
                    confirmingDeleteRole = confirmingDeleteRole,
                    onDiscardManagerDraft = {
                        draftManagerKey = effectiveLoadedManagerKey
                        editingRoleId = null
                        createRoleExpanded = false
                        createRoleDraft = SpatialModelRoleDraft()
                        confirmingDeleteRole = null
                    },
                    onEditingRoleIdChange = { editingRoleId = it },
                    onEditRoleDraftChange = { editRoleDraft = it },
                    onCreateRoleExpandedChange = { createRoleExpanded = it },
                    onCreateRoleDraftChange = { createRoleDraft = it },
                    onConfirmingDeleteRoleChange = { confirmingDeleteRole = it },
                    onSaveExistingRole = { id, draft ->
                        lastSavedRoleWasCreate = false
                        actions.onSaveModelRole(id, draft, scopeToken, hubGen)
                    },
                    onCreateNewRole = { draft ->
                        lastSavedRoleWasCreate = true
                        actions.onSaveModelRole(null, draft, scopeToken, hubGen)
                    },
                    scopeToken = scopeToken,
                    actions = actions,
                )
                SpatialAssistantModelsTab.Readiness -> ReadinessTabBody(
                    hubGen = hubGen,
                    modelsState = modelsState,
                    controlsBusy = controlsBusy,
                    scopeToken = scopeToken,
                    actions = actions,
                )
            }
        }
    }
}

@Composable
private fun ModelsFeedbackBanner(
    notice: SpatialAssistantModelsNoticeKind?,
    error: SpatialAssistantModelsErrorKind?,
    detail: String?,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isError = error != null
    val bg = if (isError) palette.dangerContainer else palette.selectedSurface
    val border = if (isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.accent
    val titleColor = if (isError) {
        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
    } else {
        palette.strongAccentInk
    }
    val headline = when {
        error != null -> when (error) {
            SpatialAssistantModelsErrorKind.NotSupported -> stringResource(R.string.spacepro_models_err_unsupported)
            SpatialAssistantModelsErrorKind.RolesUnavailable -> stringResource(R.string.spacepro_models_err_roles_unavailable)
            SpatialAssistantModelsErrorKind.ReadinessUnavailable -> stringResource(R.string.spacepro_models_err_readiness_unavailable)
            SpatialAssistantModelsErrorKind.Forbidden -> stringResource(R.string.spacepro_models_err_forbidden)
            SpatialAssistantModelsErrorKind.Conflict -> stringResource(R.string.spacepro_models_err_conflict)
            SpatialAssistantModelsErrorKind.Refused -> stringResource(R.string.spacepro_models_err_refused)
            SpatialAssistantModelsErrorKind.ExplicitSwitchRequired -> stringResource(R.string.spacepro_models_err_explicit_switch)
            SpatialAssistantModelsErrorKind.SupervisionNotAllowed -> stringResource(R.string.spacepro_models_err_supervision_not_allowed)
            SpatialAssistantModelsErrorKind.SwitchUnsupported -> stringResource(R.string.spacepro_models_err_switch_unsupported)
            SpatialAssistantModelsErrorKind.InvalidRoleId -> stringResource(R.string.spacepro_models_err_invalid_role_id)
            SpatialAssistantModelsErrorKind.RoleLimitReached -> stringResource(R.string.spacepro_models_err_role_limit)
            SpatialAssistantModelsErrorKind.DuplicateRoleId -> stringResource(R.string.spacepro_models_err_duplicate_role_id)
            SpatialAssistantModelsErrorKind.InvalidLauncher -> stringResource(R.string.spacepro_models_err_invalid_launcher)
            SpatialAssistantModelsErrorKind.InvalidModel -> stringResource(R.string.spacepro_models_err_invalid_model)
            SpatialAssistantModelsErrorKind.InvalidRoleText -> stringResource(R.string.spacepro_models_err_invalid_role_text)
            SpatialAssistantModelsErrorKind.SystemRoleConstraint -> stringResource(R.string.spacepro_models_err_system_role)
            SpatialAssistantModelsErrorKind.NoActiveConversation -> stringResource(R.string.spacepro_models_err_no_conversation)
            SpatialAssistantModelsErrorKind.NoLastGood -> stringResource(R.string.spacepro_models_err_no_last_good)
            SpatialAssistantModelsErrorKind.Offline -> stringResource(R.string.spacepro_models_err_offline)
            SpatialAssistantModelsErrorKind.Failed -> stringResource(R.string.spacepro_models_err_failed)
        }
        notice != null -> when (notice) {
            SpatialAssistantModelsNoticeKind.ModelPickSaved -> stringResource(R.string.spacepro_models_notice_pick_saved)
            SpatialAssistantModelsNoticeKind.ModelPickPinned -> stringResource(R.string.spacepro_models_notice_pick_pinned)
            SpatialAssistantModelsNoticeKind.ModelPickUnpinned -> stringResource(R.string.spacepro_models_notice_pick_unpinned)
            SpatialAssistantModelsNoticeKind.ModelPickCleared,
            SpatialAssistantModelsNoticeKind.ModelPickClearConfirmed -> stringResource(R.string.spacepro_models_notice_pick_cleared)
            SpatialAssistantModelsNoticeKind.LastGoodRestored -> stringResource(R.string.spacepro_models_notice_last_good_restored)
            SpatialAssistantModelsNoticeKind.SwitchSubmitted -> stringResource(R.string.spacepro_models_notice_switch_submitted)
            SpatialAssistantModelsNoticeKind.RoleSaved -> stringResource(R.string.spacepro_models_notice_role_saved)
            SpatialAssistantModelsNoticeKind.RoleDeleted -> stringResource(R.string.spacepro_models_notice_role_deleted)
            SpatialAssistantModelsNoticeKind.ReadinessProbed -> stringResource(R.string.spacepro_models_notice_readiness_probed)
            SpatialAssistantModelsNoticeKind.ReadinessDismissed -> stringResource(R.string.spacepro_models_notice_readiness_dismissed)
            SpatialAssistantModelsNoticeKind.ReadinessRestored -> stringResource(R.string.spacepro_models_notice_readiness_restored)
        }
        else -> ""
    }

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(bg)
            .border(1.dp, border, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = headline,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = titleColor,
            )
            if (!detail.isNullOrBlank()) {
                Text(
                    text = detail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        ModelsActionPill(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
            compact = true,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelPickerTabBody(
    hubGen: Long,
    state: SpatialUiState,
    modelsState: SpatialAssistantModelsState,
    currentSetup: PersonaModelPanel.Setup,
    isDemo: Boolean,
    controlsBusy: Boolean,
    activeSessionMachineContradicted: Boolean,
    draftModelId: String,
    draftEffort: String,
    customModelInput: String,
    onDraftModelIdChange: (String) -> Unit,
    onDraftEffortChange: (String) -> Unit,
    onCustomModelInputChange: (String) -> Unit,
    scopeToken: SpatialModelsScopeToken,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current
    val activeSession = state.activeAssistantSession
    val pickerControlsBusy = controlsBusy || activeSessionMachineContradicted
    val pickSupported = isDemo || PersonaModelPanel.MODEL_PICK in state.hubFeatures
    val pinSupported = isDemo || PersonaModelPanel.PICK_PIN in state.hubFeatures
    val hasActivePick = !activeSession?.modelPick?.launcher.isNullOrBlank()
    val isPinned = activeSession?.modelPick?.pinned == true

    // 1. Active conversation setup card
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = SpatialAssistantModelsModel.sanitizeDetail(activeSession?.title)
                    ?: stringResource(R.string.spacepro_models_active_chat_fallback),
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            val sourceLabel = when (currentSetup.source) {
                PersonaModelPanel.Source.Pick -> stringResource(R.string.spacepro_models_source_pick)
                PersonaModelPanel.Source.Default -> stringResource(R.string.spacepro_models_source_default)
                PersonaModelPanel.Source.Own -> stringResource(R.string.spacepro_models_source_own)
            }
            ModelsBadgePill(
                text = sourceLabel,
                containerColor = if (currentSetup.source == PersonaModelPanel.Source.Pick) palette.selectedSurface else palette.readingInset,
                contentColor = if (currentSetup.source == PersonaModelPanel.Source.Pick) palette.strongAccentInk else palette.secondaryInk,
            )
            if (isPinned) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_pinned_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
        }
        val rawActiveLauncherTitle = modelsState.launcherList?.launchers
            ?.firstOrNull { it.name == currentSetup.provider }
            ?.title
            ?: currentSetup.provider
        val setupSummary = listOfNotNull(
            SpatialAssistantModelsModel.sanitizeModelTarget(rawActiveLauncherTitle),
            SpatialAssistantModelsModel.sanitizeModelTarget(currentSetup.model)
                ?: stringResource(R.string.spacepro_models_launcher_default),
            SpatialAssistantModelsModel.sanitizeModelTarget(currentSetup.effort),
        ).joinToString(" · ")
        Text(
            text = stringResource(R.string.spacepro_models_current_setup_fmt, setupSummary),
            style = spatialMetaStyle(),
            color = palette.strongAccentInk,
        )
        // R24-P2-2: Keep unresolved post-clear reconciliation visibly surfaced directly from state even if transient feedback is dismissed!
        if (modelsState.clearReconcilePending) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerAccent.copy(alpha = if (palette.isDark) 0.16f else 0.10f))
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 10.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_models_clear_reconcile_pending),
                    style = spatialMetaStyle(),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                    modifier = Modifier.weight(1f),
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { actions.onRefresh(hubGen, false) },
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
        }
        if (hasActivePick) {
            // R26-P1-2: Carry the exact rendered ModelPick into pin/clear callbacks so a pick replaced by another
            // device right before the tap reaches the coordinator is rejected with Conflict!
            val pickScopeToken = scopeToken.copy(
                expectedModelPick = activeSession.modelPick,
                verifyModelPick = true,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (pinSupported) {
                    ModelsActionPill(
                        label = stringResource(
                            if (isPinned) R.string.spacepro_models_unpin_cta else R.string.spacepro_models_pin_cta,
                        ),
                        onClick = { actions.onToggleModelPickPinned(!isPinned, pickScopeToken, hubGen) },
                        enabled = !pickerControlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
                if (pickSupported) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_follow_default_cta),
                        onClick = { actions.onClearModelPick(pickScopeToken, hubGen) },
                        enabled = !pickerControlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
            }
        }
    }

    // 2. Pending explicit cross-engine / runtime switch confirmation (R19-P2-4: hidden while active session computer contradicts roster!)
    if (!activeSessionMachineContradicted) {
        modelsState.pendingSwitch?.let { pending ->
            PendingSwitchConfirmCard(
                pending = pending,
                submitting = modelsState.switchSubmitting,
                controlsBusy = pickerControlsBusy,
                onConfirm = {
                    actions.onConfirmPendingSwitch(pending.request.operationId, scopeToken, hubGen)
                },
                onCancel = {
                    actions.onCancelPendingSwitch(pending.request.operationId, hubGen)
                },
            )
        }
    }

    // 3. Launcher + Model + Effort selection
    // P2-2: Filter malformed/bidi-bearing launcher identifiers out of selectable catalog AND never silently
    // substitute the first launcher when selectedLauncherName does not match any catalog entry!
    val launchers = remember(modelsState.launcherList) {
        modelsState.launcherList?.launchers.orEmpty().filter {
            it.name.isNotBlank() && SpatialAssistantModelsModel.isValidProfileValue(it.name)
        }
    }
    val unavailable = modelsState.launcherList?.unavailable.orEmpty()
    val selectedLauncher = if (!modelsState.selectedLauncherName.isNullOrBlank()) {
        launchers.firstOrNull { it.name == modelsState.selectedLauncherName }
    } else {
        launchers.firstOrNull()
    }
    val requiresSwitch = activeSession != null && selectedLauncher != null &&
        SpatialAssistantModelsModel.requiresExplicitSwitch(activeSession, selectedLauncher)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_models_launchers_label),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        if (launchers.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_models_launchers_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                launchers.forEach { launcher ->
                    val isSel = launcher.name == selectedLauncher?.name
                    val label = SpatialAssistantModelsModel.formatLauncherSelectorLabel(launcher)
                    ModelsActionPill(
                        label = label,
                        onClick = {
                            actions.onSelectLauncher(
                                launcher.name,
                                false,
                                scopeToken,
                                hubGen,
                            )
                        },
                        enabled = !controlsBusy,
                        tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                        isSelected = isSel,
                        compact = true,
                        singleLine = false,
                    )
                }
            }
        }

        val launcherModels = modelsState.selectedLauncherModels?.takeIf {
            selectedLauncher?.name == modelsState.selectedLauncherName
        }
        val modelsRestrictedError = modelsState.selectedLauncherModelsError.takeIf {
            selectedLauncher?.name == modelsState.selectedLauncherName &&
                (it == SpatialAssistantModelsErrorKind.Forbidden || it == SpatialAssistantModelsErrorKind.NotSupported)
        }
        if (modelsState.launcherModelsLoading) {
            Text(
                text = stringResource(R.string.spacepro_models_loading_models),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else if (selectedLauncher != null && modelsRestrictedError != null) {
            // R29-P2-11: When the selected launcher's model catalog is definitively Forbidden or Unsupported,
            // surface the restriction clearly and hide editable model inputs & Apply so UI never offers dead controls!
            Text(
                text = stringResource(
                    if (modelsRestrictedError == SpatialAssistantModelsErrorKind.Forbidden) {
                        R.string.spacepro_models_err_forbidden
                    } else {
                        R.string.spacepro_models_err_unsupported
                    },
                ),
                style = spatialMetaStyle(),
                color = if (modelsRestrictedError == SpatialAssistantModelsErrorKind.Forbidden) {
                    palette.dangerAccent
                } else {
                    PicoTheme.colorScheme.labelSecondary
                },
            )
            ModelsActionPill(
                label = stringResource(R.string.spacepro_models_refresh_models_cta),
                onClick = {
                    actions.onSelectLauncher(
                        selectedLauncher.name,
                        true,
                        scopeToken,
                        hubGen,
                    )
                },
                enabled = !controlsBusy,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
        } else if (selectedLauncher != null) {
            val safeLocked = SpatialAssistantModelsModel.sanitizeDetail(launcherModels?.locked)
            if (!safeLocked.isNullOrBlank()) {
                Text(
                    text = stringResource(R.string.spacepro_models_locked_fmt, safeLocked),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            val offeredModels = launcherModels?.models.orEmpty().filter {
                SpatialAssistantModelsModel.isValidModelId(it.id)
            }
            val allowTypedModels = SpatialAssistantModelsModel.allowsTypedModel(
                state.hubFeatures,
                launcherModels,
                isDemo,
                launcherName = selectedLauncher.name,
                launcherAgent = selectedLauncher.agentType,
            )
            // P2-2 / P2-6 / P2-7 / P2-8 / P2-9: Resolve effective model & effort honoring lock, policy, aliases, and custom rows!
            val isLauncherLocked = !launcherModels?.locked.isNullOrBlank()
            val cleanCustomModelInput = SpatialAssistantModelsModel.sanitizeEditableField(customModelInput).trim()
            val typedModel = if (!isLauncherLocked && allowTypedModels) {
                cleanCustomModelInput
            } else {
                ""
            }
            val cleanDraftModel = SpatialAssistantModelsModel.sanitizeEditableField(draftModelId).trim()
            // R38-P2-13 / R38-P2-14: Share the exact same catalog matcher as `resolveSubmissionModelAndEffort` so
            // typed qualified models (`vendor/m`, `m[1m]`) never offer mismatched catalog effort pills!
            val matchedCatalogModel = SpatialAssistantModelsModel.resolveCatalogModelForDraft(
                offeredModels = offeredModels,
                cleanCustomInput = cleanCustomModelInput,
                cleanDraftModel = cleanDraftModel,
                isLauncherLocked = isLauncherLocked,
            )
            val validCatalogModel = matchedCatalogModel?.id.orEmpty()
            val selectedAgentModel = if (typedModel.isNotEmpty() || cleanCustomModelInput.isNotEmpty() || cleanDraftModel.isNotEmpty()) {
                matchedCatalogModel
            } else {
                matchedCatalogModel ?: offeredModels.firstOrNull { it.isDefault }
            }
            val isTypedCustomModel = (typedModel.isNotEmpty() && (selectedAgentModel == null || selectedAgentModel.custom)) ||
                (cleanCustomModelInput.isNotEmpty() && selectedAgentModel == null) ||
                (selectedAgentModel?.custom == true)
            val currentEfforts = SpatialAssistantModelsModel.selectableEffortsFor(
                launcherModels = launcherModels,
                selectedAgentModel = selectedAgentModel,
                isTypedCustomModel = isTypedCustomModel,
            )
            val activePickForLauncher = activeSession?.modelPick?.takeIf {
                it.launcher == selectedLauncher.name
            }
            val submission = SpatialAssistantModelsModel.resolveSubmissionModelAndEffort(
                launcherModels = launcherModels,
                offeredModels = offeredModels,
                allowTypedModels = allowTypedModels,
                draftModelId = draftModelId,
                customModelInput = customModelInput,
                draftEffort = draftEffort,
                savedPickModel = activePickForLauncher?.model,
                savedPickEffort = activePickForLauncher?.effort,
            )
            if (offeredModels.isNotEmpty() && !isLauncherLocked) {
                Text(
                    text = stringResource(R.string.spacepro_models_model_list_label),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    val launcherDefaultSelected = draftModelId.isBlank() && cleanCustomModelInput.isBlank()
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_launcher_default),
                        onClick = {
                            onDraftModelIdChange("")
                            onCustomModelInputChange("")
                            onDraftEffortChange("")
                        },
                        enabled = !controlsBusy,
                        tone = if (launcherDefaultSelected) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                        isSelected = launcherDefaultSelected,
                        compact = true,
                    )
                    offeredModels.forEach { m ->
                        val isSel = cleanCustomModelInput.isBlank() && validCatalogModel == m.id
                        val safeModelLabel = SpatialAssistantModelsModel.formatCatalogModelPillLabel(m)
                        val text = if (m.isDefault) {
                            stringResource(R.string.spacepro_models_model_default_fmt, safeModelLabel)
                        } else {
                            safeModelLabel
                        }
                        ModelsActionPill(
                            label = text,
                            onClick = {
                                onDraftModelIdChange(m.id)
                                onCustomModelInputChange("")
                                // R18-P2-9: Preserve valid saved effort (e.g. "none") when reselecting unchanged remembered custom row!
                                val nextEffort = SpatialAssistantModelsModel.resolveEffortOnCatalogModelSelect(
                                    launcherModels = launcherModels,
                                    selectedModel = m,
                                    currentDraftEffort = draftEffort,
                                    savedPickModel = activePickForLauncher?.model,
                                    savedPickEffort = activePickForLauncher?.effort,
                                )
                                if (nextEffort != draftEffort) {
                                    onDraftEffortChange(nextEffort)
                                }
                            },
                            enabled = !controlsBusy,
                            tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                            singleLine = false,
                        )
                    }
                }
            } else if (submission.unresolvedFixedModel) {
                // R20-P2-3: Allow explicitly clearing a retained draft when a launcher becomes locked or fixed with an empty catalog.
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_launcher_default),
                        onClick = {
                            onDraftModelIdChange("")
                            onCustomModelInputChange("")
                            onDraftEffortChange("")
                        },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        isSelected = false,
                        compact = true,
                    )
                }
            }

            if (currentEfforts.isNotEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_models_effort_label),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_effort_default),
                        onClick = { onDraftEffortChange("") },
                        enabled = !controlsBusy,
                        tone = if (draftEffort.isBlank()) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                        isSelected = draftEffort.isBlank(),
                        compact = true,
                    )
                    currentEfforts.forEach { ef ->
                        val isSel = draftEffort == ef
                        ModelsActionPill(
                            label = localizedEffortLabel(ef),
                            onClick = { onDraftEffortChange(ef) },
                            enabled = !controlsBusy,
                            tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                        )
                    }
                }
            }

            if (allowTypedModels) {
                TextField(
                    value = SpatialAssistantModelsModel.sanitizeEditableField(customModelInput),
                    onValueChange = { onCustomModelInputChange(SpatialAssistantModelsModel.sanitizeEditableField(it)) },
                    placeholder = { Text(stringResource(R.string.spacepro_models_custom_model_hint)) },
                    singleLine = true,
                    enabled = !controlsBusy,
                    modifier = Modifier.fillMaxWidth(),
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (requiresSwitch) R.string.spacepro_models_prepare_switch_cta else R.string.spacepro_models_apply_pick_cta,
                    ),
                    onClick = {
                        // P2-2 / P2-6 / P2-7 / P2-8 / P2-9: Submit resolved model & effort strictly matching launcher policy!
                        if (!submission.unresolvedFixedModel) {
                            actions.onApplyModelPick(
                                selectedLauncher.name,
                                submission.model,
                                submission.effort,
                                scopeToken,
                                hubGen,
                            )
                        }
                    },
                    enabled = !pickerControlsBusy && pickSupported && activeSession != null && !submission.unresolvedFixedModel,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_models_refresh_models_cta),
                    onClick = {
                        actions.onSelectLauncher(
                            selectedLauncher.name,
                            true,
                            scopeToken,
                            hubGen,
                        )
                    },
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
        }
    }

    // 4. Last good working model recovery card (R37-P2-22: show live execution runtime/channel & disable legacy un-restorable specs)
    modelsState.lastGood?.let { lastGood ->
        val summaryText = SpatialAssistantModelsModel.formatLastGoodSummary(lastGood)
        val restorable = SpatialAssistantModelsModel.isRestorableLastGood(lastGood)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.controlFill)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_models_last_good_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = summaryText.ifBlank { stringResource(R.string.spacepro_models_launcher_default) },
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            ModelsActionPill(
                label = stringResource(R.string.spacepro_models_restore_last_good_cta),
                onClick = { actions.onRestoreLastGood(scopeToken, hubGen) },
                enabled = !pickerControlsBusy && activeSession != null && restorable,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
        }
    }

    // 5. Unavailable launchers with hub reasons
    if (unavailable.isNotEmpty()) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_models_unavailable_title, unavailable.size),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.secondaryInk,
            )
            unavailable.forEach { item ->
                val titleText = SpatialAssistantModelsModel.sanitizeDetail(item.title)
                    ?: SpatialAssistantModelsModel.sanitizeDetail(item.name)
                    ?: ""
                val reasonText = SpatialAssistantModelsModel.sanitizeDetail(item.reason)
                    ?: SpatialAssistantModelsModel.sanitizeDetail(item.code)
                    ?: ""
                Text(
                    text = "$titleText — $reasonText",
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun PendingSwitchConfirmCard(
    pending: SpatialPendingSwitch,
    submitting: Boolean,
    controlsBusy: Boolean,
    onConfirm: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val targetDesc = SpatialAssistantModelsModel.formatPendingSwitchTarget(pending)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.selectedSurface)
            .border(1.dp, palette.accent, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_models_switch_confirm_title),
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.strongAccentInk,
        )
        Text(
            text = stringResource(R.string.spacepro_models_switch_confirm_body_fmt, targetDesc),
            style = spatialMetaStyle(),
            color = palette.primaryInk,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            ModelsActionPill(
                label = stringResource(
                    if (submitting) R.string.spacepro_models_switching else R.string.spacepro_models_switch_confirm_cta,
                ),
                onClick = onConfirm,
                enabled = !controlsBusy && !submitting,
                tone = ModelsPillTone.Primary,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
            ModelsActionPill(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !submitting,
                tone = ModelsPillTone.Neutral,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRolesTabBody(
    hubGen: Long,
    modelsState: SpatialAssistantModelsState,
    controlsBusy: Boolean,
    managerMismatched: Boolean,
    editingRoleId: String?,
    editRoleDraft: SpatialModelRoleDraft,
    createRoleExpanded: Boolean,
    createRoleDraft: SpatialModelRoleDraft,
    confirmingDeleteRole: Pair<String, Long>?,
    onDiscardManagerDraft: () -> Unit,
    onEditingRoleIdChange: (String?) -> Unit,
    onEditRoleDraftChange: (SpatialModelRoleDraft) -> Unit,
    onCreateRoleExpandedChange: (Boolean) -> Unit,
    onCreateRoleDraftChange: (SpatialModelRoleDraft) -> Unit,
    onConfirmingDeleteRoleChange: (Pair<String, Long>?) -> Unit,
    onSaveExistingRole: (String, SpatialModelRoleDraft) -> Unit,
    onCreateNewRole: (SpatialModelRoleDraft) -> Unit,
    scopeToken: SpatialModelsScopeToken,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current

    if (modelsState.rolesForbidden) {
        Text(
            text = stringResource(R.string.spacepro_models_err_forbidden),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    val rolesView = modelsState.rolesView
    if (!modelsState.rolesSupported || rolesView == null) {
        Text(
            text = stringResource(R.string.spacepro_models_err_roles_unavailable),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val orderedRoles = remember(rolesView) { SpatialAssistantModelsModel.orderedRoles(rolesView) }
    val customCount = remember(rolesView) { SpatialAssistantModelsModel.customRoleCount(rolesView) }
    val launchers = modelsState.launcherList?.launchers.orEmpty()

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (managerMismatched) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_models_manager_changed_banner),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_models_manager_discard_cta),
                    onClick = onDiscardManagerDraft,
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.DangerSolid,
                    compact = true,
                )
            }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_models_roles_count_fmt, customCount, MODEL_ROLE_LIMIT),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                modifier = Modifier.weight(1f),
            )
            val effDefault = SpatialAssistantModelsModel.sanitizeDetail(rolesView.effectiveDefaultRole)
                ?: SpatialAssistantModelsModel.sanitizeDetail(rolesView.defaultRole)
            if (!effDefault.isNullOrBlank()) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_roles_default_fmt, effDefault),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
        }

        orderedRoles.forEach { (id, role) ->
            // P2-6: Hide manager A's retained edit/delete draft while viewing manager B!
            val isEditing = !managerMismatched && editingRoleId == id
            val isConfirmingDelete = !managerMismatched &&
                confirmingDeleteRole?.first == id &&
                confirmingDeleteRole.second == rolesView.revision
            val lockedByOtherEdit = !managerMismatched && editingRoleId != null && editingRoleId != id
            ModelRoleCard(
                id = id,
                role = role,
                currentRevision = rolesView.revision,
                isDefault = rolesView.defaultRole == id,
                launchers = launchers,
                isEditing = isEditing,
                editDraft = if (isEditing) editRoleDraft else SpatialModelRoleDraft(),
                isConfirmingDelete = isConfirmingDelete,
                controlsBusy = controlsBusy || managerMismatched,
                editSwitchLocked = lockedByOtherEdit,
                onStartEdit = {
                    onConfirmingDeleteRoleChange(null)
                    onEditingRoleIdChange(id)
                    onEditRoleDraftChange(
                        SpatialAssistantModelsModel.draftFromRole(
                            id = id,
                            role = role,
                            isDefault = rolesView.defaultRole == id,
                            baseRevision = rolesView.revision,
                        ),
                    )
                },
                onEditDraftChange = onEditRoleDraftChange,
                onSaveEdit = { onSaveExistingRole(id, editRoleDraft) },
                onCancelEdit = { onEditingRoleIdChange(null) },
                onRequestDelete = {
                    onEditingRoleIdChange(null)
                    onConfirmingDeleteRoleChange(id to rolesView.revision)
                },
                onConfirmDelete = {
                    val capturedRev = confirmingDeleteRole?.takeIf { it.first == id }?.second ?: rolesView.revision
                    onConfirmingDeleteRoleChange(null)
                    actions.onDeleteModelRole(id, capturedRev, scopeToken, hubGen)
                },
                onCancelDelete = { onConfirmingDeleteRoleChange(null) },
            )
        }

        // Create new worker role collapsible block (R37-P2-24: enforce SpatialTokens.GapMin between form & actions)
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.controlFill)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_models_role_create_title),
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f),
                )
                val showCreateEditor = !managerMismatched && createRoleExpanded
                ModelsActionPill(
                    label = stringResource(
                        if (showCreateEditor) R.string.spacepro_close else R.string.spacepro_models_role_create_toggle,
                    ),
                    onClick = {
                        val hasUserEdits = createRoleDraft.copy(baseRevision = null) != SpatialModelRoleDraft()
                        if (!createRoleExpanded) {
                            // P1-4: Preserve original baseRevision on a retained non-empty draft so stale drafts
                            // cannot silently pass revision validation and overwrite a newer remote default!
                            if (!hasUserEdits || createRoleDraft.baseRevision == null) {
                                onCreateRoleDraftChange(createRoleDraft.copy(baseRevision = rolesView.revision))
                            }
                        } else if (!hasUserEdits) {
                            onCreateRoleDraftChange(SpatialModelRoleDraft())
                        }
                        onCreateRoleExpandedChange(!createRoleExpanded)
                    },
                    enabled = !controlsBusy && !managerMismatched && (showCreateEditor || customCount < MODEL_ROLE_LIMIT),
                    tone = if (showCreateEditor) ModelsPillTone.Neutral else ModelsPillTone.Primary,
                    compact = true,
                )
            }
            if (!managerMismatched && createRoleExpanded) {
                val createDraftStaleRev = SpatialAssistantModelsModel.staleRoleDraftRevision(createRoleDraft, rolesView.revision)
                if (createDraftStaleRev != null) {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.readingInset)
                            .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = 12.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_models_role_draft_stale_fmt, createDraftStaleRev, rolesView.revision),
                            style = spatialMetaStyle(),
                            color = palette.strongAccentInk,
                            modifier = Modifier.weight(1f),
                        )
                        ModelsActionPill(
                            label = stringResource(R.string.spacepro_models_role_draft_rebase_cta),
                            onClick = {
                                onCreateRoleDraftChange(
                                    SpatialAssistantModelsModel.rebaseRoleDraftToRevision(createRoleDraft, rolesView.revision),
                                )
                            },
                            enabled = !controlsBusy,
                            tone = ModelsPillTone.Primary,
                            compact = true,
                        )
                    }
                }
                ModelRoleEditorForm(
                    draft = createRoleDraft,
                    isSystemRole = false,
                    launchers = launchers,
                    enabled = !controlsBusy && !managerMismatched,
                    onDraftChange = onCreateRoleDraftChange,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_role_create_cta),
                        onClick = { onCreateNewRole(createRoleDraft) },
                        enabled = !controlsBusy && !managerMismatched && createDraftStaleRev == null,
                        tone = ModelsPillTone.Primary,
                        compact = true,
                    )
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = {
                            onCreateRoleDraftChange(SpatialModelRoleDraft())
                            onCreateRoleExpandedChange(false)
                        },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRoleCard(
    id: String,
    role: ModelRole,
    currentRevision: Long,
    isDefault: Boolean,
    launchers: List<AgentLauncher>,
    isEditing: Boolean,
    editDraft: SpatialModelRoleDraft,
    isConfirmingDelete: Boolean,
    controlsBusy: Boolean,
    editSwitchLocked: Boolean,
    onStartEdit: () -> Unit,
    onEditDraftChange: (SpatialModelRoleDraft) -> Unit,
    onSaveEdit: () -> Unit,
    onCancelEdit: () -> Unit,
    onRequestDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
    onCancelDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isSystem = role.isSystem(id)
    val safeId = SpatialAssistantModelsModel.sanitizeDetail(id) ?: ""
    val title = SpatialAssistantModelsModel.sanitizeDetail(role.tier.displayName) ?: safeId
    val inheritResolvedFmt = stringResource(R.string.spacepro_models_role_inherit_resolved_fmt, "%s")
    val inheritBadge = stringResource(R.string.spacepro_models_role_inherit_badge)
    val bindingSummary = SpatialAssistantModelsModel.formatRoleBindingSummary(
        role = role,
        isSystem = isSystem,
        formatInheritResolved = { inheritResolvedFmt.replaceFirst("%s", it) },
        inheritBadge = inheritBadge,
    )

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = "$title (@$safeId)",
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (isSystem) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_system_badge),
                    containerColor = palette.readingInset,
                    contentColor = palette.secondaryInk,
                )
            }
            if (isDefault) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_default_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (role.tier.readonly == true) {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_readonly_badge),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (role.tier.delegationMode == "always") {
                ModelsBadgePill(
                    text = stringResource(R.string.spacepro_models_role_always_delegate_badge),
                    containerColor = palette.readingInset,
                    contentColor = palette.primaryInk,
                )
            }
        }

        if (bindingSummary.isNotBlank()) {
            Text(
                text = bindingSummary,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
            )
        }
        val safeDesc = SpatialAssistantModelsModel.sanitizeDetail(role.tier.description)
        if (safeDesc != null) {
            Text(
                text = safeDesc,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (isEditing) {
            val editDraftStaleRev = SpatialAssistantModelsModel.staleRoleDraftRevision(editDraft, currentRevision)
            if (editDraftStaleRev != null) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_models_role_draft_stale_fmt, editDraftStaleRev, currentRevision),
                        style = spatialMetaStyle(),
                        color = palette.strongAccentInk,
                        modifier = Modifier.weight(1f),
                    )
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_role_draft_rebase_cta),
                        onClick = {
                            onEditDraftChange(
                                SpatialAssistantModelsModel.rebaseRoleDraftToRevision(editDraft, currentRevision),
                            )
                        },
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Primary,
                        compact = true,
                    )
                }
            }
            ModelRoleEditorForm(
                draft = editDraft,
                isSystemRole = isSystem,
                launchers = launchers,
                enabled = !controlsBusy,
                onDraftChange = onEditDraftChange,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_memory_save),
                    onClick = onSaveEdit,
                    enabled = !controlsBusy && editDraftStaleRev == null,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_cancel),
                    onClick = onCancelEdit,
                    enabled = !controlsBusy,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
            return
        }

        if (isConfirmingDelete && !isSystem) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_models_role_delete_confirm_fmt, safeId),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_models_role_delete_confirm_cta),
                        onClick = onConfirmDelete,
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.DangerSolid,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                    ModelsActionPill(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = onCancelDelete,
                        enabled = !controlsBusy,
                        tone = ModelsPillTone.Neutral,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                }
            }
            return
        }

        Row(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            ModelsActionPill(
                label = stringResource(R.string.spacepro_memory_edit),
                onClick = onStartEdit,
                enabled = !controlsBusy && !editSwitchLocked,
                tone = ModelsPillTone.Neutral,
                compact = true,
            )
            if (!isSystem) {
                Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                ModelsActionPill(
                    label = stringResource(R.string.spacepro_memory_delete),
                    onClick = onRequestDelete,
                    enabled = !controlsBusy && !editSwitchLocked,
                    tone = ModelsPillTone.DangerSubtle,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ModelRoleEditorForm(
    draft: SpatialModelRoleDraft,
    isSystemRole: Boolean,
    launchers: List<AgentLauncher>,
    enabled: Boolean,
    onDraftChange: (SpatialModelRoleDraft) -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (!isSystemRole) {
            TextField(
                value = SpatialAssistantModelsModel.sanitizeEditableField(draft.id),
                onValueChange = { onDraftChange(draft.copy(id = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_id_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
        }
        TextField(
            value = SpatialAssistantModelsModel.sanitizeEditableField(draft.displayName),
            onValueChange = { onDraftChange(draft.copy(displayName = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
            placeholder = { Text(stringResource(R.string.spacepro_models_role_field_name_hint)) },
            singleLine = true,
            enabled = enabled,
            modifier = Modifier.fillMaxWidth(),
        )
        TextField(
            value = SpatialAssistantModelsModel.sanitizeEditableField(draft.description),
            onValueChange = { onDraftChange(draft.copy(description = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
            placeholder = { Text(stringResource(R.string.spacepro_models_role_field_desc_hint)) },
            singleLine = true,
            enabled = enabled,
            modifier = Modifier.fillMaxWidth(),
        )
        if (isSystemRole) {
            ModelsActionPill(
                label = stringResource(
                    if (draft.inherit) R.string.spacepro_models_role_inherit_on else R.string.spacepro_models_role_inherit_off,
                ),
                onClick = { onDraftChange(draft.copy(inherit = !draft.inherit)) },
                enabled = enabled,
                tone = if (draft.inherit) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                isSelected = draft.inherit,
                compact = true,
            )
        }
        if (!isSystemRole || !draft.inherit) {
            if (launchers.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    launchers.filter {
                        it.name.isNotBlank() &&
                            !SpatialAssistantModelsModel.isExternalLauncher(it.name) &&
                            SpatialAssistantModelsModel.isValidProfileValue(it.name)
                    }.forEach { l ->
                        val isSel = draft.launcher == l.name
                        val safeLauncherLabel = SpatialAssistantModelsModel.formatLauncherSelectorLabel(
                            launcher = l,
                            includeHealthWarning = false,
                        )
                        ModelsActionPill(
                            label = safeLauncherLabel,
                            onClick = { onDraftChange(draft.copy(launcher = l.name)) },
                            enabled = enabled,
                            tone = if (isSel) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                            singleLine = false,
                        )
                    }
                }
            }
            TextField(
                value = SpatialAssistantModelsModel.sanitizeEditableField(draft.launcher),
                onValueChange = { onDraftChange(draft.copy(launcher = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_launcher_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
            TextField(
                value = SpatialAssistantModelsModel.sanitizeEditableField(draft.model),
                onValueChange = { onDraftChange(draft.copy(model = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_model_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
            TextField(
                value = SpatialAssistantModelsModel.sanitizeEditableField(draft.effort),
                onValueChange = { onDraftChange(draft.copy(effort = SpatialAssistantModelsModel.sanitizeEditableField(it))) },
                placeholder = { Text(stringResource(R.string.spacepro_models_role_field_effort_hint)) },
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.fillMaxWidth(),
            )
        }
        if (!isSystemRole) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (draft.isDefault) R.string.spacepro_models_role_default_on else R.string.spacepro_models_role_default_off,
                    ),
                    onClick = { onDraftChange(draft.copy(isDefault = !draft.isDefault)) },
                    enabled = enabled,
                    tone = if (draft.isDefault) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.isDefault,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (draft.readonly) R.string.spacepro_models_role_readonly_on else R.string.spacepro_models_role_readonly_off,
                    ),
                    onClick = { onDraftChange(draft.copy(readonly = !draft.readonly)) },
                    enabled = enabled,
                    tone = if (draft.readonly) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.readonly,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (draft.alwaysDelegate) R.string.spacepro_models_role_delegate_on else R.string.spacepro_models_role_delegate_off,
                    ),
                    onClick = { onDraftChange(draft.copy(alwaysDelegate = !draft.alwaysDelegate)) },
                    enabled = enabled,
                    tone = if (draft.alwaysDelegate) ModelsPillTone.Primary else ModelsPillTone.Neutral,
                    isSelected = draft.alwaysDelegate,
                    compact = true,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ReadinessTabBody(
    hubGen: Long,
    modelsState: SpatialAssistantModelsState,
    controlsBusy: Boolean,
    scopeToken: SpatialModelsScopeToken,
    actions: AssistantModelsActions,
) {
    val palette = LocalSpatialPalette.current
    if (modelsState.readinessForbidden) {
        Text(
            text = stringResource(R.string.spacepro_models_err_forbidden),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    val readiness = modelsState.readiness
    if (!modelsState.readinessSupported || readiness == null) {
        Text(
            text = stringResource(R.string.spacepro_models_err_readiness_unavailable),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val blocking = remember(readiness) { readiness.blockingStep() }
    val modeLabel = when (readiness.mode) {
        AssistantReadiness.FULL -> stringResource(R.string.spacepro_models_readiness_mode_full)
        AssistantReadiness.SETUP -> stringResource(R.string.spacepro_models_readiness_mode_setup)
        AssistantReadiness.CHAT_ONLY -> stringResource(R.string.spacepro_models_readiness_mode_chat_only)
        else -> SpatialAssistantModelsModel.sanitizeDetail(readiness.mode) ?: ""
    }
    val okBg = if (palette.isDark) Color(0xFF1F3B2B) else Color(0xFFE1F5E8)
    val okFg = if (palette.isDark) Color(0xFF7BE0A0) else Color(0xFF156E37)

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // Overview header + action controls
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.controlFill)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .padding(horizontal = 14.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = SpatialAssistantModelsModel.sanitizeDetail(readiness.machine?.name)
                        ?: SpatialAssistantModelsModel.sanitizeDetail(readiness.machine?.id)
                        ?: stringResource(R.string.spacepro_models_readiness_title),
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                ModelsBadgePill(
                    text = modeLabel,
                    containerColor = if (readiness.ready) okBg else palette.dangerContainer,
                    contentColor = if (readiness.ready) okFg else {
                        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                    },
                )
                if (readiness.dismissed) {
                    ModelsBadgePill(
                        text = stringResource(R.string.spacepro_models_readiness_dismissed_badge),
                        containerColor = palette.readingInset,
                        contentColor = palette.secondaryInk,
                    )
                }
            }
            SpatialAssistantModelsModel.formatReadinessLauncher(readiness.launcher)?.let { safeReadinessLauncher ->
                Text(
                    text = stringResource(R.string.spacepro_models_readiness_launcher_fmt, safeReadinessLauncher),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            if (blocking != null) {
                Text(
                    text = stringResource(
                        R.string.spacepro_models_readiness_blocking_fmt,
                        SpatialAssistantModelsModel.sanitizeDetail(blocking.title)
                            ?: localizedReadinessStepTitle(blocking.id),
                    ),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
            }
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                ModelsActionPill(
                    label = stringResource(
                        if (modelsState.readinessProbing) {
                            R.string.spacepro_models_readiness_probing
                        } else {
                            R.string.spacepro_models_readiness_probe_cta
                        },
                    ),
                    onClick = { actions.onProbeReadiness(scopeToken, hubGen) },
                    enabled = !controlsBusy && !modelsState.readinessProbing,
                    tone = ModelsPillTone.Primary,
                    compact = true,
                )
                ModelsActionPill(
                    label = stringResource(
                        if (readiness.dismissed) {
                            R.string.spacepro_models_readiness_restore_cta
                        } else {
                            R.string.spacepro_models_readiness_dismiss_cta
                        },
                    ),
                    onClick = { actions.onSetReadinessDismissed(!readiness.dismissed, scopeToken, hubGen) },
                    enabled = !controlsBusy && !modelsState.readinessProbing,
                    tone = ModelsPillTone.Neutral,
                    compact = true,
                )
            }
        }

        // Probe result card
        readiness.probe?.let { probe ->
            val probeDetail = if (probe.ok) {
                val modelText = SpatialAssistantModelsModel.sanitizeModelTarget(probe.model)
                    ?: SpatialAssistantModelsModel.sanitizeModelTarget(probe.agent)
                    ?: ""
                val ms = probe.millis ?: 0L
                stringResource(R.string.spacepro_models_probe_ok_fmt, modelText, ms)
            } else {
                SpatialAssistantModelsModel.sanitizeDetail(probe.error)
                    ?: stringResource(R.string.spacepro_models_probe_failed)
            }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(if (probe.ok) okBg else palette.dangerContainer)
                    .border(
                        1.dp,
                        if (probe.ok) okFg.copy(alpha = 0.35f) else palette.dangerAccent.copy(alpha = 0.45f),
                        RoundedCornerShape(SpatialTokens.ControlRadius),
                    )
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text(
                    text = probeDetail,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (probe.ok) okFg else {
                        if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                    },
                    modifier = Modifier.weight(1f),
                )
            }
        }

        // Individual checklist steps
        readiness.steps.forEach { step ->
            val (badgeLabel, badgeBg, badgeFg) = when (step.state) {
                ReadinessStep.OK -> Triple(
                    stringResource(R.string.spacepro_models_step_ok),
                    okBg,
                    okFg,
                )
                ReadinessStep.PROBLEM -> Triple(
                    stringResource(R.string.spacepro_models_step_problem),
                    palette.dangerContainer,
                    if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                ReadinessStep.TODO -> Triple(
                    stringResource(R.string.spacepro_models_step_todo),
                    palette.selectedSurface,
                    palette.strongAccentInk,
                )
                ReadinessStep.CHECKING -> Triple(
                    stringResource(R.string.spacepro_models_step_checking),
                    palette.selectedSurface,
                    palette.strongAccentInk,
                )
                ReadinessStep.SKIPPED -> Triple(
                    stringResource(R.string.spacepro_models_step_skipped),
                    palette.readingInset,
                    palette.secondaryInk,
                )
                else -> Triple(
                    stringResource(R.string.spacepro_models_step_unknown),
                    palette.readingInset,
                    palette.secondaryInk,
                )
            }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.controlFill)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = SpatialAssistantModelsModel.sanitizeDetail(step.title) ?: localizedReadinessStepTitle(step.id),
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    val safeDetail = SpatialAssistantModelsModel.sanitizeDetail(step.detail)
                    val safeVersion = SpatialAssistantModelsModel.sanitizeDetail(step.version)
                    val subtitle = listOfNotNull(
                        safeDetail,
                        safeVersion?.takeIf { safeDetail?.contains(it) != true },
                    ).joinToString(" · ")
                    if (subtitle.isNotBlank()) {
                        Text(
                            text = subtitle,
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                ModelsBadgePill(
                    text = badgeLabel,
                    containerColor = badgeBg,
                    contentColor = badgeFg,
                )
            }
        }
    }
}

@Composable
private fun localizedEffortLabel(effort: String): String = when (effort.lowercase()) {
    "minimal" -> stringResource(R.string.spacepro_models_effort_minimal)
    "low" -> stringResource(R.string.spacepro_models_effort_low)
    "medium" -> stringResource(R.string.spacepro_models_effort_medium)
    "high" -> stringResource(R.string.spacepro_models_effort_high)
    "xhigh" -> stringResource(R.string.spacepro_models_effort_xhigh)
    "max" -> stringResource(R.string.spacepro_models_effort_max)
    "ultra" -> stringResource(R.string.spacepro_models_effort_ultra)
    else -> SpatialAssistantModelsModel.sanitizeDetail(effort) ?: ""
}

@Composable
private fun localizedReadinessStepTitle(stepId: String): String = when (stepId) {
    ReadinessStep.COMPUTER -> stringResource(R.string.spacepro_models_step_computer)
    ReadinessStep.CLAUDE -> stringResource(R.string.spacepro_models_step_launcher)
    ReadinessStep.MODEL -> stringResource(R.string.spacepro_models_step_model)
    ReadinessStep.FIRST_MESSAGE -> stringResource(R.string.spacepro_models_step_first_message)
    else -> SpatialAssistantModelsModel.sanitizeDetail(stepId) ?: ""
}
