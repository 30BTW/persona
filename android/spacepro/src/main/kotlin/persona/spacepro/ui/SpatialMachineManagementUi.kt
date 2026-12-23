package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.QuotaWindow
import persona.spacepro.R
import persona.spacepro.state.SpatialDeployPhase
import persona.spacepro.state.SpatialGatewayQuotasState
import persona.spacepro.state.SpatialLauncherHealthCategory
import persona.spacepro.state.SpatialLauncherSourceKind
import persona.spacepro.state.SpatialMachineDetailManagementState
import persona.spacepro.state.SpatialMachineErrorKind
import persona.spacepro.state.SpatialMachineFeedback
import persona.spacepro.state.SpatialMachineManagementModel
import persona.spacepro.state.SpatialMachineNoticeKind
import persona.spacepro.state.SpatialMachineRemovePrompt
import persona.spacepro.state.SpatialMachineRenameDraft
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Callbacks for Wave 45 Native Machine Management inside the relaxed SpacePro Machines workbench. */
@Immutable
data class MachineManagementCallbacks(
    val onLoadRuntime: (machineId: String, forceRefresh: Boolean, expectedManagerOwner: String?) -> Unit = { _, _, _ -> },
    val onStartHerdr: (machineId: String, expectedManagerOwner: String?) -> Unit = { _, _ -> },
    val onLoadLauncherQuota: (machineId: String, launcherName: String, forceRefresh: Boolean, expectedManagerOwner: String?) -> Unit = { _, _, _, _ -> },
    val onToggleGatewayQuotas: () -> Unit = {},
    val onRefreshGatewayQuotas: () -> Unit = {},
    val onReconnect: (machineId: String, expectedManagerOwner: String?) -> Unit = { _, _ -> },
    val onDeploy: (machineId: String, expectedManagerOwner: String?) -> Unit = { _, _ -> },
    val onOpenRename: (machineId: String, expectedManagerOwner: String?) -> Unit = { _, _ -> },
    val onUpdateRenameDraft: (machineId: String, draftName: String, draftToken: Long) -> Unit = { _, _, _ -> },
    val onCloseRename: (draftToken: Long) -> Unit = {},
    val onSubmitRename: (machineId: String, overrideName: String?, draftToken: Long) -> Unit = { _, _, _ -> },
    val onOpenRemoveConfirm: (machineId: String, expectedManagerOwner: String?) -> Unit = { _, _ -> },
    val onCloseRemoveConfirm: (confirmToken: Long) -> Unit = {},
    val onConfirmRemove: (machineId: String, confirmToken: Long) -> Unit = { _, _ -> },
    val onDismissMachineFeedback: (machineId: String, feedbackToken: Long) -> Unit = { _, _ -> },
    val onDismissGlobalFeedback: (feedbackToken: Long) -> Unit = {},
)

/** Top-level feedback banner (for example after a computer has been removed from the list). */
@Composable
internal fun SpatialGlobalMachineFeedbackBanner(
    feedback: SpatialMachineFeedback?,
    onDismiss: (feedbackToken: Long) -> Unit,
    modifier: Modifier = Modifier,
) {
    if (feedback == null) return
    val token = feedback.token
    SpatialMachineFeedbackBanner(
        feedback = feedback,
        onDismiss = { onDismiss(token) },
        modifier = modifier,
    )
}

/** Collapsible hub-wide Gateway Quotas summary panel mounted at the top of the Machines workbench. */
@Composable
internal fun SpatialGatewayQuotasSection(
    quotas: SpatialGatewayQuotasState,
    onToggleExpanded: () -> Unit,
    onRefresh: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
) {
    val palette = LocalSpatialPalette.current
    val expandedLabel = stringResource(
        if (quotas.expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    val toggleLabel = if (quotas.loaded && !quotas.unsupported && quotas.gateways.isNotEmpty()) {
        stringResource(R.string.spacepro_machine_mgmt_gateway_quotas_count_fmt, quotas.gateways.size)
    } else {
        stringResource(R.string.spacepro_machine_mgmt_gateway_quotas_title)
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cardSurface)
            .padding(horizontal = 18.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Button(
                onClick = onToggleExpanded,
                enabled = enabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedLabel },
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (quotas.expanded) palette.accentFill else palette.controlFill,
                    contentColor = if (quotas.expanded) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = toggleLabel,
                    style = spatialMetaStyle(),
                    color = if (quotas.expanded) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
            if (quotas.expanded) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = onRefresh,
                    enabled = enabled && !quotas.loading,
                )
            }
        }

        if (!quotas.expanded || !enabled) return

        when {
            quotas.unsupported -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_gateway_quotas_unsupported),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            quotas.loading && quotas.gateways.isEmpty() -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_gateway_quotas_loading),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            (quotas.failed || !quotas.error.isNullOrBlank()) && quotas.gateways.isEmpty() -> {
                Text(
                    text = quotas.error?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            quotas.gateways.isEmpty() -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_gateway_quotas_empty),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            else -> {
                if (quotas.failed || !quotas.error.isNullOrBlank()) {
                    val errText = quotas.error?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed)
                    Text(
                        text = stringResource(R.string.spacepro_machine_mgmt_cached_refresh_failed_fmt, errText),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
                quotas.gateways.forEach { answer ->
                    SpatialQuotaAnswerCard(answer = answer)
                }
            }
        }
    }
}

/**
 * Self-contained native management, Herdr runtime, launchers, and per-launcher quota section
 * mounted inside each computer card in the relaxed Machines workbench.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMachineManagementSection(
    machine: Machine,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    state: SpatialUiState,
    callbacks: MachineManagementCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val mid = machine.id
    val mm = state.machineManagement
    val renderedOwner = SpatialMachineManagementModel.normalizeManagerOwner(machine.manager)
    val rawDetail = mm.forMachine(mid)
    val detail = if (rawDetail.ownerTracked && rawDetail.observedManagerOwner != renderedOwner) {
        SpatialMachineDetailManagementState()
    } else {
        rawDetail
    }
    val isDemo = state.workspaceMode == WorkspaceMode.Demo
    val managementAvailable = SpatialMachineManagementModel.isManagementAvailable(state.workspaceMode)
    val canRename = managementAvailable && SpatialMachineManagementModel.canRename(isDemo, state.hubFeatures)
    val canRemove = managementAvailable && SpatialMachineManagementModel.canRemove(isDemo, state.hubFeatures)
    val liveRemovalOnlineAndFresh = isDemo ||
        (SpatialMachineManagementModel.isLiveDestructiveOnline(state.workspaceMode) && mm.liveRemovalAuthorized)
    val activeRenameDraft = mm.renameDraft?.takeIf { it.machineId == mid && it.managerOwner == renderedOwner }
    val activeRemovePrompt = mm.removePrompt?.takeIf {
        it.machineId == mid && it.managerOwner == renderedOwner && it.displayName == machine.displayName
    }

    LaunchedEffect(
        expanded,
        mid,
        renderedOwner,
        machine.online,
        detail.runtimeReloadGen,
        state.workspaceMode,
        state.machineManagement.hubGeneration,
    ) {
        if (expanded && managementAvailable) {
            callbacks.onLoadRuntime(mid, false, renderedOwner)
        }
    }

    val expandedLabel = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    val toggleLabel = if (detail.launchersLoaded && detail.launchers.isNotEmpty()) {
        stringResource(R.string.spacepro_machine_mgmt_toggle_count, detail.launchers.size)
    } else {
        stringResource(R.string.spacepro_machine_mgmt_toggle)
    }

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        // Always surface active deploy status, deploy failure, or pending restart notice even while collapsed.
        if (machine.deploying || detail.deploying) {
            val phaseLabel = deployPhaseText(machine.deployPhase)
            Text(
                text = if (phaseLabel != null) {
                    stringResource(R.string.spacepro_machine_mgmt_deploy_status_fmt, phaseLabel)
                } else {
                    stringResource(R.string.spacepro_machine_mgmt_deploying)
                },
                style = spatialMetaStyle(),
                color = palette.workingText,
            )
        } else if (!machine.deployError.isNullOrBlank()) {
            val redactedDeployErr = SpatialMachineManagementModel.redactErrorText(machine.deployError)
            if (!redactedDeployErr.isNullOrBlank()) {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_deploy_error_fmt, redactedDeployErr),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
        }

        if (detail.restartRequired) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.readingInset)
                    .border(1.dp, palette.workingDot.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_machine_mgmt_restart_required_badge),
                    accent = palette.workingText,
                )
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_restart_required_banner),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f),
                )
            }
        }

        detail.feedback?.let { fb ->
            val fbToken = fb.token
            SpatialMachineFeedbackBanner(
                feedback = fb,
                onDismiss = { callbacks.onDismissMachineFeedback(mid, fbToken) },
            )
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Button(
                onClick = onToggleExpanded,
                enabled = managementAvailable,
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedLabel },
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (expanded) palette.accentFill else palette.controlFill,
                    contentColor = if (expanded) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = toggleLabel,
                    style = spatialMetaStyle(),
                    color = if (expanded) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
            if (expanded) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { callbacks.onLoadRuntime(mid, true, renderedOwner) },
                    enabled = managementAvailable && !detail.herdrLoading && !detail.launchersLoading,
                )
            }
        }

        if (!expanded || !managementAvailable) return

        // Lifecycle action row: Reconnect, Redeploy, feature-gated Rename, feature-gated Remove.
        val secondaryColors = ButtonDefaults.buttonColors(
            containerColor = palette.controlFill,
            contentColor = palette.primaryInk,
        )
        val canDeployNow = managementAvailable && SpatialMachineManagementModel.canTriggerDeploy(machine, detail.deploying) && !detail.removing
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(
                if (canRemove) SpatialTokens.DestructiveGap else SpatialTokens.GapMin,
            ),
            verticalArrangement = Arrangement.spacedBy(
                if (canRemove) SpatialTokens.DestructiveGap else SpatialTokens.GapMin,
            ),
        ) {
            Button(
                onClick = { callbacks.onReconnect(mid, renderedOwner) },
                enabled = managementAvailable && !detail.reconnecting && !detail.removing,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) {
                Text(
                    text = stringResource(
                        if (detail.reconnecting) R.string.spacepro_machine_mgmt_reconnecting
                        else R.string.spacepro_machine_mgmt_reconnect,
                    ),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
            Button(
                onClick = { callbacks.onDeploy(mid, renderedOwner) },
                enabled = canDeployNow,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) {
                Text(
                    text = stringResource(
                        if (machine.deploying || detail.deploying) R.string.spacepro_machine_mgmt_deploying
                        else R.string.spacepro_machine_mgmt_redeploy,
                    ),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
            if (canRename) {
                Button(
                    onClick = {
                        if (activeRenameDraft != null) {
                            callbacks.onCloseRename(activeRenameDraft.draftToken)
                        } else {
                            callbacks.onOpenRename(mid, renderedOwner)
                        }
                    },
                    enabled = !detail.removing && mm.renameDraft?.saving != true,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = if (activeRenameDraft != null) {
                        ButtonDefaults.buttonColors(containerColor = palette.accentFill, contentColor = palette.onAccent)
                    } else {
                        secondaryColors
                    },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_machine_mgmt_rename),
                        style = spatialMetaStyle(),
                        color = if (activeRenameDraft != null) palette.onAccent else palette.primaryInk,
                        maxLines = 1,
                    )
                }
            }
            if (canRemove) {
                Button(
                    onClick = {
                        if (activeRemovePrompt != null) {
                            callbacks.onCloseRemoveConfirm(activeRemovePrompt.confirmToken)
                        } else {
                            callbacks.onOpenRemoveConfirm(mid, renderedOwner)
                        }
                    },
                    enabled = liveRemovalOnlineAndFresh &&
                        !detail.removing &&
                        mm.removePrompt?.removing != true &&
                        mm.renameDraft?.let { it.machineId == mid && it.saving } != true,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = if (activeRemovePrompt != null) {
                        ButtonDefaults.buttonColors(
                            containerColor = palette.dangerAccent,
                            contentColor = palette.onDangerAccent,
                        )
                    } else {
                        ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        )
                    },
                ) {
                    Text(
                        text = stringResource(
                            if (detail.removing) R.string.spacepro_machine_mgmt_removing
                            else R.string.spacepro_machine_mgmt_remove,
                        ),
                        style = spatialMetaStyle(),
                        color = if (activeRemovePrompt != null) palette.onDangerAccent else palette.dangerAccent,
                        maxLines = 1,
                    )
                }
            }
        }

        if (machine.canDeploy == false && !machine.deployReason.isNullOrBlank()) {
            val redactedReason = SpatialMachineManagementModel.redactErrorText(machine.deployReason)
            if (!redactedReason.isNullOrBlank()) {
                Text(
                    text = redactedReason,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
        }

        // Inline Rename Form (gated by machine_rename)
        if (activeRenameDraft != null && canRename) {
            val draftToken = activeRenameDraft.draftToken
            SpatialMachineRenamePanel(
                draft = activeRenameDraft,
                onChange = { callbacks.onUpdateRenameDraft(mid, it, draftToken) },
                onSave = { callbacks.onSubmitRename(mid, null, draftToken) },
                onResetToId = { callbacks.onSubmitRename(mid, "", draftToken) },
                onCancel = { callbacks.onCloseRename(draftToken) },
            )
        }

        // Inline 2-Step Remove Confirmation (gated by machine_remove and fresh live online socket authority)
        if (activeRemovePrompt != null && canRemove && liveRemovalOnlineAndFresh) {
            val confirmToken = activeRemovePrompt.confirmToken
            SpatialMachineRemoveConfirmPanel(
                prompt = activeRemovePrompt,
                onConfirm = { callbacks.onConfirmRemove(mid, confirmToken) },
                onCancel = { callbacks.onCloseRemoveConfirm(confirmToken) },
            )
        }

        // Herdr Runtime Strip
        SpatialMachineHerdrCard(
            machine = machine,
            detail = detail,
            onStartHerdr = { callbacks.onStartHerdr(mid, renderedOwner) },
        )

        // Launchers & Per-Launcher Quotas
        SpatialMachineLaunchersCard(
            machineId = mid,
            detail = detail,
            onCheckQuota = { launcherName, refresh ->
                callbacks.onLoadLauncherQuota(mid, launcherName, refresh, renderedOwner)
            },
        )
    }
}

@Composable
private fun SpatialMachineRenamePanel(
    draft: SpatialMachineRenameDraft,
    onChange: (String) -> Unit,
    onSave: () -> Unit,
    onResetToId: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val count = SpatialMachineManagementModel.codePointLength(draft.draftName)
    val overLimit = count > SpatialMachineManagementModel.MAX_MACHINE_NAME_LENGTH
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            BasicTextField(
                value = draft.draftName,
                onValueChange = onChange,
                enabled = !draft.saving,
                singleLine = true,
                textStyle = spatialMetaStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                cursorBrush = SolidColor(palette.accent),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                keyboardActions = KeyboardActions(onDone = { onSave() }),
                modifier = Modifier
                    .weight(1f)
                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
                decorationBox = { innerTextField ->
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.controlFill)
                            .border(
                                1.dp,
                                if (overLimit || draft.errorKind != null) palette.dangerAccent else palette.subtleBorder,
                                RoundedCornerShape(SpatialTokens.ControlRadius),
                            )
                            .padding(horizontal = 14.dp, vertical = 12.dp),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (draft.draftName.isEmpty()) {
                            Text(
                                text = stringResource(R.string.spacepro_machine_mgmt_rename_placeholder),
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelTertiary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        innerTextField()
                    }
                },
            )
            Text(
                text = stringResource(
                    R.string.spacepro_machine_mgmt_rename_count_fmt,
                    count,
                    SpatialMachineManagementModel.MAX_MACHINE_NAME_LENGTH,
                ),
                style = spatialMetaStyle(),
                color = if (overLimit) palette.dangerAccent else palette.secondaryInk,
            )
        }

        if (draft.errorKind != null || !draft.errorDetail.isNullOrBlank()) {
            Text(
                text = resolveErrorText(draft.errorKind, draft.errorDetail),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Button(
                onClick = onSave,
                enabled = !draft.saving && !overLimit,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.accentFill,
                    contentColor = palette.onAccent,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (draft.saving) R.string.spacepro_machine_mgmt_rename_saving
                        else R.string.spacepro_machine_mgmt_rename_save,
                    ),
                    style = spatialMetaStyle(),
                    color = palette.onAccent,
                    maxLines = 1,
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_machine_mgmt_rename_reset),
                onClick = onResetToId,
                enabled = !draft.saving,
            )
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !draft.saving,
            )
        }
    }
}

@Composable
private fun SpatialMachineRemoveConfirmPanel(
    prompt: SpatialMachineRemovePrompt,
    onConfirm: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_machine_mgmt_remove_confirm_title_fmt, prompt.displayName),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.dangerAccent,
        )
        Text(
            text = stringResource(R.string.spacepro_machine_mgmt_remove_confirm_id_fmt, prompt.machineId),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
        )
        if (!prompt.managerOwner.isNullOrBlank()) {
            Text(
                text = stringResource(R.string.spacepro_machine_mgmt_remove_confirm_manager_fmt, prompt.managerOwner),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        Text(
            text = stringResource(R.string.spacepro_machine_mgmt_remove_confirm_body),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        if (prompt.errorKind != null || !prompt.errorDetail.isNullOrBlank()) {
            Text(
                text = resolveErrorText(prompt.errorKind, prompt.errorDetail),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
        Row(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Button(
                onClick = onConfirm,
                enabled = !prompt.removing,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.dangerAccent,
                    contentColor = palette.onDangerAccent,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (prompt.removing) R.string.spacepro_machine_mgmt_removing
                        else R.string.spacepro_machine_mgmt_remove_confirm_action,
                    ),
                    style = spatialMetaStyle(),
                    color = palette.onDangerAccent,
                    maxLines = 1,
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !prompt.removing,
            )
        }
    }
}

@Composable
private fun SpatialMachineHerdrCard(
    machine: Machine,
    detail: SpatialMachineDetailManagementState,
    onStartHerdr: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_machine_mgmt_herdr_title),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.weight(1f),
            )
            val herdr = detail.herdr
            if (herdr != null && !detail.herdrUnsupported) {
                val (statusLabel, accent) = when {
                    herdr.running -> stringResource(R.string.spacepro_machine_mgmt_herdr_running) to palette.positiveText
                    herdr.known -> stringResource(R.string.spacepro_machine_mgmt_herdr_stopped) to palette.workingText
                    else -> stringResource(R.string.spacepro_machine_mgmt_herdr_unknown) to palette.secondaryInk
                }
                WorkbenchTag(label = statusLabel, accent = accent)
                WorkbenchTag(
                    label = stringResource(
                        if (herdr.autostart) R.string.spacepro_machine_mgmt_herdr_autostart_on
                        else R.string.spacepro_machine_mgmt_herdr_autostart_off,
                    ),
                    accent = palette.secondaryInk,
                )
            }
        }

        when {
            detail.herdrUnsupported -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_herdr_unsupported),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            detail.herdrLoading && detail.herdr == null -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_herdr_loading),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            (detail.herdrFailed || !detail.herdrError.isNullOrBlank()) && detail.herdr == null -> {
                Text(
                    text = detail.herdrError?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            detail.herdr != null -> {
                if (detail.herdrFailed || !detail.herdrError.isNullOrBlank()) {
                    val errText = detail.herdrError?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed)
                    Text(
                        text = stringResource(R.string.spacepro_machine_mgmt_cached_refresh_failed_fmt, errText),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
                if (!detail.herdr.running) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Button(
                            onClick = onStartHerdr,
                            enabled = machine.online && !detail.herdrStarting && !detail.removing,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(
                                text = stringResource(
                                    if (detail.herdrStarting) R.string.spacepro_machine_mgmt_herdr_starting
                                    else R.string.spacepro_machine_mgmt_herdr_start,
                                ),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun SpatialMachineLaunchersCard(
    machineId: String,
    detail: SpatialMachineDetailManagementState,
    onCheckQuota: (launcherName: String, forceRefresh: Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_machine_mgmt_launchers_title),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        when {
            detail.launchersLoading && !detail.launchersLoaded -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_launchers_loading),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            (detail.launchersFailed || !detail.launchersError.isNullOrBlank()) && detail.launchers.isEmpty() -> {
                Text(
                    text = detail.launchersError?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            detail.launchers.isEmpty() -> {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_launchers_empty),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            else -> {
                if (detail.launchersFailed || !detail.launchersError.isNullOrBlank()) {
                    val errText = detail.launchersError?.takeIf(String::isNotBlank)
                        ?: stringResource(R.string.spacepro_machine_mgmt_err_failed)
                    Text(
                        text = stringResource(R.string.spacepro_machine_mgmt_cached_refresh_failed_fmt, errText),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }
                detail.launchers.forEach { launcher ->
                    SpatialMachineLauncherRow(
                        machineId = machineId,
                        launcher = launcher,
                        quotaState = detail.quotaByLauncher[launcher.name],
                        onCheckQuota = { force -> onCheckQuota(launcher.name, force) },
                    )
                }
            }
        }
    }
}

@Composable
private fun SpatialMachineLauncherRow(
    machineId: String,
    launcher: AgentLauncher,
    quotaState: persona.spacepro.state.SpatialLauncherQuotaState?,
    onCheckQuota: (forceRefresh: Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val healthCat = SpatialMachineManagementModel.launcherHealthCategory(launcher.health)
    val healthAccent = when (healthCat) {
        SpatialLauncherHealthCategory.Ok -> palette.positiveText
        SpatialLauncherHealthCategory.Warning -> palette.workingText
        SpatialLauncherHealthCategory.Error -> palette.dangerAccent
        SpatialLauncherHealthCategory.Unknown -> palette.secondaryInk
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = SpatialMachineManagementModel.formatLauncherTitle(launcher),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                val sourceLabel = when (SpatialMachineManagementModel.launcherSourceKind(launcher.source)) {
                    SpatialLauncherSourceKind.Managed -> stringResource(R.string.spacepro_machine_mgmt_source_managed)
                    SpatialLauncherSourceKind.Path -> stringResource(R.string.spacepro_machine_mgmt_source_path)
                    SpatialLauncherSourceKind.ShellProfile -> stringResource(R.string.spacepro_machine_mgmt_source_shell)
                    SpatialLauncherSourceKind.Config -> stringResource(R.string.spacepro_machine_mgmt_source_config)
                    SpatialLauncherSourceKind.Other -> stringResource(R.string.spacepro_machine_mgmt_source_other)
                    null -> null
                }
                val meta = listOfNotNull(
                    SpatialMachineManagementModel.formatLauncherModel(launcher),
                    sourceLabel,
                ).joinToString(" · ")
                if (meta.isNotEmpty()) {
                    Text(
                        text = meta,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            val hasHealthState = !launcher.health?.state.isNullOrBlank()
            val healthLabel = when (healthCat) {
                SpatialLauncherHealthCategory.Ok -> stringResource(R.string.spacepro_machine_mgmt_health_ok)
                SpatialLauncherHealthCategory.Warning -> stringResource(R.string.spacepro_machine_mgmt_health_warning)
                SpatialLauncherHealthCategory.Error -> stringResource(R.string.spacepro_machine_mgmt_health_error)
                SpatialLauncherHealthCategory.Unknown -> if (hasHealthState) {
                    stringResource(R.string.spacepro_machine_mgmt_health_unknown)
                } else {
                    null
                }
            }
            if (!healthLabel.isNullOrBlank()) {
                WorkbenchTag(label = healthLabel, accent = healthAccent)
            }
            val hasAnswer = quotaState?.answer != null
            val isLoading = quotaState?.loading == true
            SpatialGitPillButton(
                label = stringResource(
                    when {
                        isLoading -> R.string.spacepro_machine_mgmt_launcher_checking_quota
                        hasAnswer -> R.string.spacepro_machine_mgmt_launcher_refresh_quota
                        else -> R.string.spacepro_machine_mgmt_launcher_check_quota
                    },
                ),
                onClick = { onCheckQuota(hasAnswer) },
                enabled = !isLoading,
            )
        }

        val healthError = SpatialMachineManagementModel.redactErrorText(launcher.health?.error)
        if (!healthError.isNullOrBlank()) {
            Text(
                text = healthError,
                style = spatialMetaStyle(),
                color = healthAccent,
            )
        }

        if (quotaState != null) {
            val hasQuotaError = quotaState.failed || !quotaState.error.isNullOrBlank()
            val quotaErrText = quotaState.error?.takeIf(String::isNotBlank)
                ?: stringResource(R.string.spacepro_machine_mgmt_err_failed)
            val answerRendersErrorItself = quotaState.answer != null &&
                quotaState.answer.quota == null &&
                !quotaState.answer.unsupported
            if (hasQuotaError && quotaState.answer != null && !answerRendersErrorItself) {
                Text(
                    text = stringResource(R.string.spacepro_machine_mgmt_cached_refresh_failed_fmt, quotaErrText),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            when {
                quotaState.answer != null -> SpatialQuotaAnswerCard(
                    answer = quotaState.answer,
                    fallbackMachineId = machineId,
                )
                hasQuotaError -> Text(
                    text = quotaErrText,
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
        }
    }
}

@Composable
private fun SpatialQuotaAnswerCard(
    answer: LauncherQuotaAnswer,
    fallbackMachineId: String? = null,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (answer.unsupported) {
            Text(
                text = stringResource(R.string.spacepro_machine_mgmt_quota_unsupported),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
            return
        }
        val quota = answer.quota
        if (quota == null) {
            val redactedErr = SpatialMachineManagementModel.redactErrorText(answer.error)
            Text(
                text = redactedErr?.takeIf(String::isNotBlank)
                    ?: stringResource(R.string.spacepro_machine_mgmt_err_failed),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            return
        }
        val header = SpatialMachineManagementModel.formatQuotaHeader(answer, fallbackMachineId)
        if (!header.isNullOrEmpty()) {
            Text(
                text = header,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        quota.budget.forEach { window ->
            SpatialQuotaWindowBar(window = window)
        }
        quota.pools.forEach { pool ->
            val redactedName = SpatialMachineManagementModel.redactQuotaLabel(pool.name)
            val redactedDetail = SpatialMachineManagementModel.redactQuotaLabel(pool.detail)
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = listOfNotNull(
                        redactedName?.takeIf(String::isNotBlank),
                        redactedDetail?.takeIf(String::isNotBlank),
                    ).joinToString(" — "),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    modifier = Modifier.weight(1f),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                pool.state?.takeIf(String::isNotBlank)?.let { st ->
                    val lower = st.trim().lowercase()
                    val (poolLabel, poolAccent) = when (lower) {
                        "ok", "available" -> stringResource(R.string.spacepro_machine_mgmt_pool_available) to palette.positiveText
                        "cooldown" -> stringResource(R.string.spacepro_machine_mgmt_pool_cooldown) to palette.workingText
                        "partial" -> stringResource(R.string.spacepro_machine_mgmt_pool_partial) to palette.workingText
                        "exhausted" -> stringResource(R.string.spacepro_machine_mgmt_pool_exhausted) to palette.dangerAccent
                        "error", "restricted", "unavailable" -> stringResource(R.string.spacepro_machine_mgmt_pool_unavailable) to palette.dangerAccent
                        else -> stringResource(R.string.spacepro_machine_mgmt_pool_unknown) to palette.secondaryInk
                    }
                    WorkbenchTag(label = poolLabel, accent = poolAccent)
                }
            }
            pool.windows.forEach { window ->
                SpatialQuotaWindowBar(window = window)
            }
        }
        quota.usage.forEach { u ->
            val redactedUsageLabel = SpatialMachineManagementModel.redactQuotaLabel(u.label)
                ?.takeIf(String::isNotBlank)
                ?: stringResource(R.string.spacepro_machine_mgmt_quota_usage_default_label)
            Text(
                text = stringResource(
                    R.string.spacepro_machine_mgmt_quota_usage_fmt,
                    redactedUsageLabel,
                    u.requests,
                    SpatialMachineManagementModel.formatCompactCount(u.tokens),
                ),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        SpatialMachineManagementModel.redactErrorText(quota.note)?.takeIf(String::isNotBlank)?.let { note ->
            Text(text = note, style = spatialMetaStyle(), color = palette.secondaryInk)
        }
    }
}

@Composable
private fun SpatialQuotaWindowBar(window: QuotaWindow) {
    val palette = LocalSpatialPalette.current
    val ratio = SpatialMachineManagementModel.quotaRatio(window)
    val amount = SpatialMachineManagementModel.formatQuotaWindowAmount(
        window = window,
        requestsSuffix = stringResource(R.string.spacepro_machine_mgmt_quota_unit_requests),
    )
    val fill = when {
        window.exhausted || (ratio != null && ratio >= 0.9f) -> palette.dangerAccent
        ratio != null && ratio >= 0.7f -> palette.workingDot
        else -> palette.accent
    }
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = SpatialMachineManagementModel.redactQuotaLabel(window.label).orEmpty(),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                modifier = Modifier.weight(1f),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (window.exhausted) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_machine_mgmt_quota_exhausted),
                    accent = palette.dangerAccent,
                )
            } else if (amount != null) {
                Text(
                    text = amount,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
            }
        }
        if (ratio != null) {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(6.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(palette.controlFill),
            ) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth(ratio.coerceAtLeast(0.02f))
                        .height(6.dp)
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(fill),
                )
            }
        }
    }
}

@Composable
private fun SpatialMachineFeedbackBanner(
    feedback: SpatialMachineFeedback,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val message = if (feedback.isError) {
        resolveErrorText(feedback.errorKind, feedback.detail)
    } else {
        resolveNoticeText(feedback.noticeKind, feedback.detail)
    }
    val accent = if (feedback.isError) palette.dangerAccent else palette.accent
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(accent.copy(alpha = 0.10f))
            .border(1.dp, accent.copy(alpha = 0.35f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = message,
            style = spatialMetaStyle(),
            color = if (feedback.isError) palette.dangerAccent else PicoTheme.colorScheme.labelPrimary,
            modifier = Modifier.weight(1f),
        )
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@Composable
private fun deployPhaseText(phase: String?): String? = when (SpatialMachineManagementModel.deployPhaseOf(phase)) {
    SpatialDeployPhase.WaitingIdle -> stringResource(R.string.spacepro_machine_mgmt_deploy_phase_waiting_idle)
    SpatialDeployPhase.Draining -> stringResource(R.string.spacepro_machine_mgmt_deploy_phase_draining)
    SpatialDeployPhase.Transferring -> stringResource(R.string.spacepro_machine_mgmt_deploy_phase_transferring)
    SpatialDeployPhase.Restarting -> stringResource(R.string.spacepro_machine_mgmt_deploy_phase_restarting)
    SpatialDeployPhase.Confirming -> stringResource(R.string.spacepro_machine_mgmt_deploy_phase_confirming)
    SpatialDeployPhase.Unknown -> null
}

@Composable
private fun resolveNoticeText(kind: SpatialMachineNoticeKind?, detail: String?): String = when (kind) {
    SpatialMachineNoticeKind.Reconnecting -> stringResource(R.string.spacepro_machine_mgmt_notice_reconnecting)
    SpatialMachineNoticeKind.Reconnected -> stringResource(R.string.spacepro_machine_mgmt_notice_reconnected)
    SpatialMachineNoticeKind.DeployStarted -> stringResource(R.string.spacepro_machine_mgmt_notice_deploy_started)
    SpatialMachineNoticeKind.DeployCompleted -> stringResource(R.string.spacepro_machine_mgmt_notice_deploy_completed)
    SpatialMachineNoticeKind.Renamed -> stringResource(R.string.spacepro_machine_mgmt_notice_renamed)
    SpatialMachineNoticeKind.RemovalRequested -> stringResource(R.string.spacepro_machine_mgmt_notice_removal_requested)
    SpatialMachineNoticeKind.Removed -> stringResource(R.string.spacepro_machine_mgmt_notice_removed)
    SpatialMachineNoticeKind.RemovedRestartRequired -> stringResource(R.string.spacepro_machine_mgmt_restart_required_banner)
    SpatialMachineNoticeKind.HerdrStarted -> stringResource(R.string.spacepro_machine_mgmt_notice_herdr_started)
    SpatialMachineNoticeKind.QuotasRefreshed -> stringResource(R.string.spacepro_machine_mgmt_notice_quotas_refreshed)
    null -> detail.orEmpty()
}

@Composable
private fun resolveErrorText(kind: SpatialMachineErrorKind?, detail: String?): String {
    val base = when (kind) {
        SpatialMachineErrorKind.InvalidName -> stringResource(R.string.spacepro_machine_mgmt_err_invalid_name)
        SpatialMachineErrorKind.Forbidden -> stringResource(R.string.spacepro_machine_mgmt_err_forbidden)
        SpatialMachineErrorKind.NotFound -> stringResource(R.string.spacepro_machine_mgmt_err_not_found)
        SpatialMachineErrorKind.DefaultMachine -> stringResource(R.string.spacepro_machine_mgmt_err_default_machine)
        SpatialMachineErrorKind.LinkSwitchInProgress -> stringResource(R.string.spacepro_machine_mgmt_err_link_switch)
        SpatialMachineErrorKind.Offline -> stringResource(R.string.spacepro_machine_mgmt_err_offline)
        SpatialMachineErrorKind.Unsupported -> stringResource(R.string.spacepro_machine_mgmt_err_unsupported)
        SpatialMachineErrorKind.Failed, null -> stringResource(R.string.spacepro_machine_mgmt_err_failed)
    }
    return if (kind == SpatialMachineErrorKind.Failed && !detail.isNullOrBlank()) detail else base
}
