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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.OutboundApprovalStatus
import persona.core.contracts.Session
import persona.core.contracts.StandingAuthorization
import persona.core.contracts.api.AlwaysGrant
import persona.core.contracts.api.ExtensionTrust
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.TaskTrustKind
import persona.spacepro.R
import persona.spacepro.state.SpatialAssistantGovernanceErrorKind
import persona.spacepro.state.SpatialAssistantGovernanceModel
import persona.spacepro.state.SpatialAssistantGovernanceNoticeKind
import persona.spacepro.state.SpatialAssistantGovernanceState
import persona.spacepro.state.SpatialAssistantGovernanceTab
import persona.spacepro.state.SpatialExtensionInstallFingerprint
import persona.spacepro.state.SpatialExtensionTrustItem
import persona.spacepro.state.SpatialGovernanceScopeToken
import persona.spacepro.state.SpatialOutboundDisplayKind
import persona.spacepro.state.SpatialOwnerConfirmationTarget
import persona.spacepro.state.SpatialSkillInspection
import persona.spacepro.state.SpatialSkillSourceKind
import persona.spacepro.state.SpatialSkillsFilter
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

/** Generation-fenced callbacks for Wave 44 Assistant Governance, Trust Grants, Outbound Messages & Skills. */
class AssistantGovernanceActions(
    val onSyncScope: (expectedHubGen: Long) -> Unit = {},
    val onReopenSection: (expectedHubGen: Long) -> Unit = onSyncScope,
    val onRefresh: (expectedHubGen: Long) -> Unit,
    val onRevokeAlwaysGrant: (keyHash: String, expectedGrant: AlwaysGrant?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit,
    val onRevokeStandingAuthorization: (id: String, expectedStanding: StandingAuthorization?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit,
    val onRevokeTaskTrust: (key: String, expectedTaskTrust: TaskTrustKind?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit,
    val onSetAgentCommunication: (enabled: Boolean, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit,
    val onCheckOutboundApproval: (expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit,
    val onChangeConversationCategory: (category: String, add: Boolean, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit = { _, _, _, _ -> },
    val onToggleExtensionCategory: (extensionId: String, category: String, grant: Boolean, expectedRevision: String?, expectedOwner: String?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long, expectedInstallFingerprint: SpatialExtensionInstallFingerprint?) -> Unit = { _, _, _, _, _, _, _, _ -> },
    val onSetExtensionTrustLevel: (extensionId: String, trust: String, expectedRevision: String?, expectedOwner: String?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long, expectedInstallFingerprint: SpatialExtensionInstallFingerprint?) -> Unit = { _, _, _, _, _, _, _ -> },
    val onSaveExtensionTrust: (extensionId: String, trust: String, categories: List<String>, expectedRevision: String?, expectedOwner: String?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long, expectedInstallFingerprint: SpatialExtensionInstallFingerprint?) -> Unit,
    val onSelectSkillsFilter: (filter: SpatialSkillsFilter, expectedHubGen: Long) -> Unit,
    val onSetSkillsQuery: (query: String, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onLoadSkillDetail: (
        skillName: String,
        file: String,
        expectedScope: SpatialGovernanceScopeToken?,
        expectedMachineId: String?,
        expectedHubGen: Long,
    ) -> Unit = { _, _, _, _, _ -> },
    val onCloseSkillDetail: (
        expectedScope: SpatialGovernanceScopeToken?,
        expectedMachineId: String?,
        expectedHubGen: Long,
    ) -> Unit = { _, _, _ -> },
    val onDismissFeedback: (expectedHubGen: Long) -> Unit,
    val onAcknowledgeRestartWarning: (expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onAcknowledgeResetWarning: (keyHash: String?, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onRetryAlwaysGrantReset: (keyHash: String, expectedScope: SpatialGovernanceScopeToken?, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    val onPrepareOwnerConfirmation: (
        extensionId: String,
        configured: Boolean,
        expectedRevision: String?,
        expectedOwner: String?,
        expectedScope: SpatialGovernanceScopeToken?,
        expectedHubGen: Long,
        expectedInstallFingerprint: SpatialExtensionInstallFingerprint?,
    ) -> Unit = { _, _, _, _, _, _, _ -> },
    val onCancelOwnerConfirmation: (expectedHubGen: Long) -> Unit = {},
)

private enum class GovernancePillTone {
    Primary,
    Neutral,
    DangerSubtle,
    DangerSolid,
}

@Composable
private fun GovernanceActionPill(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: GovernancePillTone = GovernancePillTone.Neutral,
    isSelected: Boolean = false,
    compact: Boolean = false,
    singleLine: Boolean = true,
    // R36-P2-15: Enforce SpatialTokens hit-target minimums (>= 56 dp compact / 60 dp standard) across all Governance controls.
    minHeight: Dp = if (compact) SpatialTokens.CompactHitMin else SpatialTokens.HitMin,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val bgColor = when (tone) {
        GovernancePillTone.Primary -> palette.accentFill
        GovernancePillTone.Neutral -> if (isSelected) palette.selectedSurface else palette.controlFill
        GovernancePillTone.DangerSubtle -> palette.dangerContainer
        GovernancePillTone.DangerSolid -> palette.dangerAccent
    }
    val fgColor = when (tone) {
        GovernancePillTone.Primary -> palette.onAccent
        GovernancePillTone.Neutral -> if (isSelected) palette.strongAccentInk else palette.primaryInk
        GovernancePillTone.DangerSubtle -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
        GovernancePillTone.DangerSolid -> Color.White
    }
    val borderColor = when (tone) {
        GovernancePillTone.Primary -> palette.accentFill.copy(alpha = 0.85f)
        GovernancePillTone.Neutral -> if (isSelected) palette.accent else palette.subtleBorder
        GovernancePillTone.DangerSubtle -> palette.dangerAccent.copy(alpha = 0.42f)
        GovernancePillTone.DangerSolid -> palette.dangerAccent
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
private fun GovernanceBadgePill(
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
private fun GovernanceSectionErrorRow(
    controlsBusy: Boolean,
    onRetry: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.4f), RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_section_load_error),
            style = spatialMetaStyle(),
            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
            modifier = Modifier.weight(1f),
        )
        GovernanceActionPill(
            label = stringResource(R.string.spacepro_gov_retry_cta),
            onClick = onRetry,
            enabled = !controlsBusy,
            compact = true,
        )
    }
}

@Composable
internal fun SpatialAssistantGovernanceSection(
    state: SpatialUiState,
    actions: AssistantGovernanceActions,
    modifier: Modifier = Modifier,
) {
    val hubGen = state.machineTelemetry.hubGeneration
    val govState = state.assistantGovernance
    val activeSession = state.activeAssistantSession
    val activeManager = SpatialAssistantGovernanceModel.normalizeManager(activeSession?.manager)

    var expanded by remember(hubGen) { mutableStateOf(false) }
    var activeTab by remember(hubGen) { mutableStateOf(SpatialAssistantGovernanceTab.TrustGrants) }
    // P1-2 / P2-1 / P2-7 / R30-P2-3: Key revoke confirmations on exact rendered grant identity AND active + loaded + pinned scope.
    var confirmingAlwaysGrant by remember(
        hubGen,
        activeManager,
        govState.loadedManager,
        govState.loadedPinnedManager,
        activeSession?.key,
        govState.loadedSessionKey,
    ) {
        mutableStateOf<AlwaysGrant?>(null)
    }
    var confirmingStanding by remember(hubGen, activeManager, govState.loadedManager, govState.loadedPinnedManager) {
        mutableStateOf<StandingAuthorization?>(null)
    }
    var confirmingTaskTrust by remember(hubGen, activeManager, govState.loadedManager, govState.loadedPinnedManager) {
        mutableStateOf<TaskTrustKind?>(null)
    }

    LaunchedEffect(govState.alwaysGrants, govState.standingList, govState.taskTrust) {
        if (confirmingAlwaysGrant != null && confirmingAlwaysGrant !in govState.alwaysGrants) {
            confirmingAlwaysGrant = null
        }
        if (confirmingStanding != null && confirmingStanding !in govState.standingList.authorizations) {
            confirmingStanding = null
        }
        if (confirmingTaskTrust != null && confirmingTaskTrust !in govState.taskTrust) {
            confirmingTaskTrust = null
        }
    }

    // R21-P1-7: Always revalidate default-manager ownership when reopening Governance!
    LaunchedEffect(expanded, hubGen) {
        if (expanded) {
            actions.onReopenSection(hubGen)
        }
    }

    // R21-P1-8 / R35-P2-7: Guard conversation-scoped reads & writes when active conversation's computer belongs to
    // a different manager, and automatically re-sync governance scope whenever machine ownership updates!
    val effectiveLoadedManager = activeManager ?: govState.loadedPinnedManager
    val isDefaultEffective = activeManager == null ||
        (state.observedDefaultManagerGen == hubGen &&
            state.observedDefaultManagerId != null &&
            effectiveLoadedManager == state.observedDefaultManagerId)
    val activeSessionMachine = activeSession?.machineId?.takeIf(String::isNotBlank)
    val activeSessionMachinePresenceAndOwner = remember(state.machines, activeSessionMachine) {
        activeSessionMachine?.let { id ->
            val machine = state.machines.firstOrNull { it.id == id }
            (machine != null) to machine?.manager
        }
    }
    val activeSessionMachineContradicted = state.workspaceMode != persona.spacepro.state.WorkspaceMode.Demo &&
        activeSessionMachine != null &&
        state.machines.firstOrNull { it.id == activeSessionMachine }?.let { machine ->
            val mMgr = SpatialAssistantGovernanceModel.normalizeManager(machine.manager)
            if (mMgr == null) !isDefaultEffective else mMgr != effectiveLoadedManager
        } == true

    LaunchedEffect(
        expanded,
        hubGen,
        activeManager,
        activeSession?.key,
        state.observedDefaultManagerGen,
        state.observedDefaultManagerId,
        state.observedDefaultManagerEpoch,
        activeSessionMachinePresenceAndOwner,
        activeSessionMachineContradicted,
    ) {
        if (expanded) {
            actions.onSyncScope(hubGen)
        }
    }

    // P2-1 / P2-8 / R21-P1-7: Keep top-level scope visibility bound ONLY to the active conversation's manager;
    // block Extension Trust mutations while default-manager ownership is unresolved or obsolete!
    val sharedDefaultObsolete = activeManager == null &&
        state.observedDefaultManagerGen == hubGen &&
        (govState.loadedPinnedManager != state.observedDefaultManagerId ||
            govState.loadedPinnedManagerEpoch != state.observedDefaultManagerEpoch)
    val extensionTrustOwnerObsolete = !govState.extensionTrustOwnerChecked || (
        state.observedDefaultManagerGen == hubGen &&
            (govState.extensionTrustManagerId != state.observedDefaultManagerId ||
                govState.extensionTrustOwnerEpoch != state.observedDefaultManagerEpoch) &&
            (govState.extensionTrustCheckedDefaultManagerId != state.observedDefaultManagerId ||
                govState.extensionTrustCheckedOwnerEpoch != state.observedDefaultManagerEpoch)
        )
    val scopeMismatched = !govState.loaded ||
        govState.loadedManager != activeManager ||
        govState.loadedSessionKey != activeSession?.key ||
        sharedDefaultObsolete
    val grantCount = if (scopeMismatched) 0 else SpatialAssistantGovernanceModel.totalTrustGrantCount(govState)
    val skillCount = if (scopeMismatched) 0 else (govState.skills?.skills?.size ?: 0)
    val summary = when {
        govState.loading && scopeMismatched -> stringResource(R.string.spacepro_gov_loading)
        scopeMismatched -> stringResource(R.string.spacepro_gov_summary_tap)
        else -> stringResource(R.string.spacepro_gov_summary_fmt, grantCount, govState.extensionTrusts.size, skillCount)
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_gov_section_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        Column(
            modifier = modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            // P2-3: Include outboundPolling so enabled controls always match coordinator launchMutation guards.
            val controlsBusy = govState.busy || govState.loading || govState.outboundPolling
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
                    SpatialAssistantGovernanceTab.entries.forEach { tab ->
                        val isSel = activeTab == tab
                        val label = when (tab) {
                            SpatialAssistantGovernanceTab.TrustGrants ->
                                stringResource(R.string.spacepro_gov_tab_grants, grantCount)
                            SpatialAssistantGovernanceTab.OutboundAndExtensions ->
                                stringResource(R.string.spacepro_gov_tab_outbound_ext)
                            SpatialAssistantGovernanceTab.Skills ->
                                stringResource(R.string.spacepro_gov_tab_skills, skillCount)
                        }
                        GovernanceActionPill(
                            label = label,
                            onClick = { activeTab = tab },
                            tone = if (isSel) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                            isSelected = isSel,
                            compact = true,
                        )
                    }
                }
                GovernanceActionPill(
                    label = stringResource(R.string.spacepro_workbench_refresh),
                    onClick = { actions.onRefresh(hubGen) },
                    enabled = !controlsBusy,
                    tone = GovernancePillTone.Neutral,
                    compact = true,
                )
            }

            // R19-P1-2: Never display a previous conversation's notice (such as AlwaysGrantRevokedRestartRequired)
            // while viewing another conversation during scope mismatch; keep refresh errors visible & dismissible!
            val visibleNotice = if (scopeMismatched) null else govState.feedbackKind
            if (visibleNotice != null || govState.feedbackErrorKind != null) {
                GovernanceFeedbackBanner(
                    notice = visibleNotice,
                    error = govState.feedbackErrorKind,
                    detail = govState.feedbackDetail,
                    onDismiss = { actions.onDismissFeedback(hubGen) },
                )
            }

            if (scopeMismatched) {
                if (govState.loading) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_loading),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                } else if (govState.feedbackErrorKind != null) {
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                } else {
                    Text(
                        text = stringResource(R.string.spacepro_gov_summary_tap),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                return@Column
            }

            val extensionsAuthoritative = state.workspaceMode == WorkspaceMode.Demo || state.hubParity.extensionsAuthoritative
            val conversationScopeContradicted = govState.conversationScopeContradicted || activeSessionMachineContradicted
            when (activeTab) {
                SpatialAssistantGovernanceTab.TrustGrants -> TrustGrantsTabBody(
                    hubGen = hubGen,
                    activeSession = activeSession,
                    govState = govState,
                    controlsBusy = controlsBusy,
                    sessionWriteBlocked = controlsBusy || conversationScopeContradicted,
                    conversationContradicted = conversationScopeContradicted,
                    confirmingAlwaysGrant = confirmingAlwaysGrant,
                    confirmingStanding = confirmingStanding,
                    confirmingTaskTrust = confirmingTaskTrust,
                    onConfirmingAlwaysChange = { confirmingAlwaysGrant = it },
                    onConfirmingStandingChange = { confirmingStanding = it },
                    onConfirmingTaskTrustChange = { confirmingTaskTrust = it },
                    actions = actions,
                )
                SpatialAssistantGovernanceTab.OutboundAndExtensions -> OutboundAndExtensionsTabBody(
                    hubGen = hubGen,
                    activeSession = activeSession,
                    installedExtensions = state.hubParity.extensions,
                    extensionsAuthoritative = extensionsAuthoritative,
                    govState = govState,
                    controlsBusy = controlsBusy,
                    sessionWriteBlocked = controlsBusy || conversationScopeContradicted,
                    conversationContradicted = conversationScopeContradicted,
                    extensionTrustOwnerObsolete = extensionTrustOwnerObsolete,
                    actions = actions,
                )
                SpatialAssistantGovernanceTab.Skills -> SkillsTabBody(
                    hubGen = hubGen,
                    govState = govState,
                    controlsBusy = controlsBusy,
                    actions = actions,
                )
            }
        }
    }
}

@Composable
private fun GovernanceFeedbackBanner(
    notice: SpatialAssistantGovernanceNoticeKind?,
    error: SpatialAssistantGovernanceErrorKind?,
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
            SpatialAssistantGovernanceErrorKind.Unsupported -> stringResource(R.string.spacepro_gov_err_unsupported)
            SpatialAssistantGovernanceErrorKind.Forbidden -> stringResource(R.string.spacepro_gov_err_forbidden)
            SpatialAssistantGovernanceErrorKind.Conflict -> stringResource(R.string.spacepro_gov_err_conflict)
            SpatialAssistantGovernanceErrorKind.Refused -> stringResource(R.string.spacepro_gov_err_refused)
            SpatialAssistantGovernanceErrorKind.InvalidInput -> stringResource(R.string.spacepro_gov_err_invalid)
            SpatialAssistantGovernanceErrorKind.NoActiveConversation -> stringResource(R.string.spacepro_gov_err_no_conversation)
            SpatialAssistantGovernanceErrorKind.Offline -> stringResource(R.string.spacepro_gov_err_offline)
            SpatialAssistantGovernanceErrorKind.Failed -> stringResource(R.string.spacepro_gov_err_failed)
        }
        notice != null -> when (notice) {
            SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevoked -> stringResource(R.string.spacepro_gov_notice_always_revoked)
            SpatialAssistantGovernanceNoticeKind.AlwaysGrantRevokedRestartRequired ->
                stringResource(R.string.spacepro_gov_notice_always_revoked_restart)
            SpatialAssistantGovernanceNoticeKind.StandingRevoked -> stringResource(R.string.spacepro_gov_notice_standing_revoked)
            SpatialAssistantGovernanceNoticeKind.TaskTrustRevoked -> stringResource(R.string.spacepro_gov_notice_task_trust_revoked)
            SpatialAssistantGovernanceNoticeKind.OutboundApprovalPending -> stringResource(R.string.spacepro_gov_notice_outbound_pending)
            SpatialAssistantGovernanceNoticeKind.OutboundApprovalApproved -> stringResource(R.string.spacepro_gov_notice_outbound_approved)
            SpatialAssistantGovernanceNoticeKind.OutboundApprovalDeclined -> stringResource(R.string.spacepro_gov_notice_outbound_declined)
            SpatialAssistantGovernanceNoticeKind.OutboundApprovalExpired -> stringResource(R.string.spacepro_gov_notice_outbound_expired)
            SpatialAssistantGovernanceNoticeKind.OutboundUnchanged -> stringResource(R.string.spacepro_gov_notice_outbound_unchanged)
            SpatialAssistantGovernanceNoticeKind.ConversationCategoriesSaved ->
                stringResource(R.string.spacepro_gov_notice_conv_cats_saved)
            SpatialAssistantGovernanceNoticeKind.ExtensionTrustSaved -> stringResource(R.string.spacepro_gov_notice_ext_trust_saved)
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
            val safeDetail = SpatialAssistantGovernanceModel.sanitizeDetail(detail)
            if (safeDetail != null) {
                Text(
                    text = safeDetail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        GovernanceActionPill(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
            compact = true,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TrustGrantsTabBody(
    hubGen: Long,
    activeSession: Session?,
    govState: SpatialAssistantGovernanceState,
    controlsBusy: Boolean,
    sessionWriteBlocked: Boolean,
    conversationContradicted: Boolean,
    confirmingAlwaysGrant: AlwaysGrant?,
    confirmingStanding: StandingAuthorization?,
    confirmingTaskTrust: TaskTrustKind?,
    onConfirmingAlwaysChange: (AlwaysGrant?) -> Unit,
    onConfirmingStandingChange: (StandingAuthorization?) -> Unit,
    onConfirmingTaskTrustChange: (TaskTrustKind?) -> Unit,
    actions: AssistantGovernanceActions,
) {
    val palette = LocalSpatialPalette.current
    val conversationScopeLabel = SpatialAssistantGovernanceModel.formatConversationScopeLabel(
        session = activeSession,
        loadedSessionKey = govState.loadedSessionKey,
    )
    val conversationTargetBanner = conversationScopeLabel?.let {
        stringResource(R.string.spacepro_gov_conv_target_fmt, it)
    }

    // 1. Standing Authorizations
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_standing_title, govState.standingList.authorizations.size),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        when {
            govState.standingForbidden -> Text(
                text = stringResource(R.string.spacepro_gov_err_forbidden),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            govState.standingError != null && govState.standingList.authorizations.isEmpty() ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            !govState.standingSupported -> Text(
                text = stringResource(R.string.spacepro_gov_standing_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            govState.standingList.authorizations.isEmpty() -> Text(
                text = stringResource(R.string.spacepro_gov_standing_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                // R32-P2-5: Surface section reload error / unverified rows above retained entries and disable actions
                // on unverified rows until authoritative reconciliation succeeds!
                if (govState.standingError != null || govState.unverifiedStandingIds.isNotEmpty()) {
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                }
                govState.standingList.authorizations.forEach { grant ->
                    val rowUnverified = grant.id in govState.unverifiedStandingIds
                    StandingAuthorizationCard(
                        grant = grant,
                        confirming = confirmingStanding == grant && !rowUnverified,
                        controlsBusy = controlsBusy || rowUnverified,
                        onRequestRevoke = {
                            onConfirmingAlwaysChange(null)
                            onConfirmingTaskTrustChange(null)
                            onConfirmingStandingChange(grant)
                        },
                        onConfirmRevoke = {
                            onConfirmingStandingChange(null)
                            actions.onRevokeStandingAuthorization(
                                grant.id,
                                grant,
                                SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                hubGen,
                            )
                        },
                        onCancelRevoke = { onConfirmingStandingChange(null) },
                    )
                }
            }
        }
    }

    // 2. Always-Allow conversation grants
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_always_title, govState.alwaysGrants.size),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        if (conversationTargetBanner != null) {
            Text(
                text = conversationTargetBanner,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
                maxLines = 1,
                softWrap = false,
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
            )
        }
        if (govState.alwaysGrantRestartRequired) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_gov_notice_always_revoked_restart),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                    modifier = Modifier.weight(1f),
                )
                GovernanceActionPill(
                    label = stringResource(R.string.spacepro_close),
                    onClick = {
                        actions.onAcknowledgeRestartWarning(
                            SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                            hubGen,
                        )
                    },
                    enabled = !controlsBusy,
                    tone = GovernancePillTone.Neutral,
                    compact = true,
                    minHeight = SpatialTokens.CompactHitMin,
                )
            }
        }
        if (govState.alwaysGrantResetUnverified) {
            // R35-P2-5 / R35-P2-18: Enforce 56 dp compact hit targets & 24 dp separation between destructive
            // Retry Reset and adjacent Close, and bind Close to the exact displayed banner hash!
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_gov_always_reset_unverified),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                )
                Row(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    // R37-P2-11: Clear Retry Reset actionability on definitive Forbidden/Unsupported/Error while
                    // keeping the unresolved warning banner and Close control visible!
                    if (govState.alwaysGrantsSupported && !govState.alwaysGrantsForbidden && govState.alwaysGrantsError == null) {
                        govState.alwaysGrantResetRetryHash?.takeIf(String::isNotBlank)?.let { retryHash ->
                            GovernanceActionPill(
                                label = stringResource(R.string.spacepro_gov_always_reset_retry),
                                onClick = {
                                    actions.onRetryAlwaysGrantReset(
                                        retryHash,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                    )
                                },
                                enabled = !sessionWriteBlocked,
                                tone = GovernancePillTone.DangerSolid,
                                compact = true,
                                minHeight = SpatialTokens.CompactHitMin,
                            )
                        }
                    }
                    GovernanceActionPill(
                        label = stringResource(R.string.spacepro_close),
                        onClick = {
                            actions.onAcknowledgeResetWarning(
                                govState.alwaysGrantResetBannerHash,
                                SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                hubGen,
                            )
                        },
                        enabled = !controlsBusy,
                        tone = GovernancePillTone.Neutral,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                }
            }
        }
        when {
            conversationContradicted -> {
                Text(
                    text = stringResource(R.string.spacepro_gov_conversation_scope_conflict),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            }
            govState.alwaysGrantsForbidden -> Text(
                text = stringResource(R.string.spacepro_gov_err_forbidden),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            govState.alwaysGrantsError != null && govState.alwaysGrants.isEmpty() ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            !govState.alwaysGrantsSupported -> Text(
                text = stringResource(R.string.spacepro_gov_always_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            govState.alwaysGrants.isEmpty() -> Text(
                text = stringResource(R.string.spacepro_gov_always_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                if (govState.alwaysGrantsError != null || govState.unverifiedAlwaysGrantHashes.isNotEmpty()) {
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                }
                govState.alwaysGrants.forEach { grant ->
                    // R35-P1-2: Disable ordinary Revoke whenever grants failed to reload OR this row is unverified!
                    val rowUnverified = govState.alwaysGrantsError != null || grant.keyHash in govState.unverifiedAlwaysGrantHashes
                    val isConfirming = confirmingAlwaysGrant == grant && !rowUnverified
                    // R25-P2-5 / R26-P2-5: Preserve exact tool target AND distinct keyHash in both row & revocation confirmation!
                    val (alwaysPrimary, alwaysDistinctHash) = SpatialAssistantGovernanceModel.formatAlwaysGrantIdentity(grant)
                    val alwaysConfirmDetail = SpatialAssistantGovernanceModel.formatAlwaysGrantConfirmDetail(
                        grant = grant,
                        conversationTarget = conversationTargetBanner,
                    )
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.controlFill)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                Text(
                                    text = alwaysPrimary,
                                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                    maxLines = 1,
                                    softWrap = false,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .horizontalScroll(rememberScrollState()),
                                )
                                if (alwaysDistinctHash != null) {
                                    Text(
                                        text = alwaysDistinctHash,
                                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                                        color = palette.secondaryInk,
                                        maxLines = 1,
                                        softWrap = false,
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .horizontalScroll(rememberScrollState()),
                                    )
                                }
                                SpatialAssistantGovernanceModel.sanitizeDetail(grant.createdAt)?.let { ts ->
                                    Text(
                                        text = ts,
                                        style = spatialMetaStyle(),
                                        color = palette.secondaryInk,
                                    )
                                }
                            }
                            if (!isConfirming) {
                                GovernanceActionPill(
                                    label = stringResource(R.string.spacepro_gov_revoke_cta),
                                    onClick = {
                                        onConfirmingStandingChange(null)
                                        onConfirmingTaskTrustChange(null)
                                        onConfirmingAlwaysChange(grant)
                                    },
                                    enabled = !sessionWriteBlocked && !rowUnverified,
                                    tone = GovernancePillTone.DangerSubtle,
                                    compact = true,
                                    minHeight = SpatialTokens.CompactHitMin,
                                )
                            }
                        }
                        if (isConfirming) {
                            RevokeConfirmRow(
                                message = stringResource(R.string.spacepro_gov_always_revoke_confirm),
                                targetDetail = alwaysConfirmDetail,
                                controlsBusy = sessionWriteBlocked || rowUnverified,
                                onConfirm = {
                                    onConfirmingAlwaysChange(null)
                                    actions.onRevokeAlwaysGrant(
                                        grant.keyHash,
                                        grant,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                    )
                                },
                                onCancel = { onConfirmingAlwaysChange(null) },
                            )
                        }
                    }
                }
            }
        }
    }

    // 3. Remembered Task-Start Trust kinds
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_task_trust_title, govState.taskTrust.size),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        when {
            govState.taskTrustForbidden -> Text(
                text = stringResource(R.string.spacepro_gov_err_forbidden),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            govState.taskTrustError != null && govState.taskTrust.isEmpty() ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            !govState.taskTrustSupported -> Text(
                text = stringResource(R.string.spacepro_gov_task_trust_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            govState.taskTrust.isEmpty() -> Text(
                text = stringResource(R.string.spacepro_gov_task_trust_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                if (govState.taskTrustError != null || govState.unverifiedTaskTrustKeys.isNotEmpty()) {
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                }
                govState.taskTrust.forEach { item ->
                    val rowUnverified = item.key in govState.unverifiedTaskTrustKeys
                    val isConfirming = confirmingTaskTrust == item && !rowUnverified
                    // R25-P2-5 / R26-P2-5: Preserve exact whitespace in machine + cwd AND show distinct item.key!
                    val (taskPrimary, taskDistinctKey) = SpatialAssistantGovernanceModel.formatTaskTrustIdentity(item)
                    val taskConfirmDetail = SpatialAssistantGovernanceModel.formatTaskTrustConfirmDetail(item)
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.controlFill)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                Text(
                                    text = taskPrimary,
                                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                    maxLines = 1,
                                    softWrap = false,
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .horizontalScroll(rememberScrollState()),
                                )
                                if (taskDistinctKey != null) {
                                    Text(
                                        text = taskDistinctKey,
                                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                                        color = palette.secondaryInk,
                                        maxLines = 1,
                                        softWrap = false,
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .horizontalScroll(rememberScrollState()),
                                    )
                                }
                            }
                            if (item.readonly) {
                                GovernanceBadgePill(
                                    text = stringResource(R.string.spacepro_gov_badge_readonly),
                                    containerColor = palette.selectedSurface,
                                    contentColor = palette.strongAccentInk,
                                )
                            }
                            if (item.ambiguous) {
                                GovernanceBadgePill(
                                    text = stringResource(R.string.spacepro_gov_badge_ambiguous),
                                    containerColor = palette.dangerContainer,
                                    contentColor = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                                )
                            }
                            if (!isConfirming) {
                                GovernanceActionPill(
                                    label = stringResource(R.string.spacepro_gov_forget_cta),
                                    onClick = {
                                        onConfirmingAlwaysChange(null)
                                        onConfirmingStandingChange(null)
                                        onConfirmingTaskTrustChange(item)
                                    },
                                    enabled = !controlsBusy && !rowUnverified,
                                    tone = GovernancePillTone.DangerSubtle,
                                    compact = true,
                                    minHeight = SpatialTokens.CompactHitMin,
                                )
                            }
                        }
                        if (isConfirming) {
                            RevokeConfirmRow(
                                message = stringResource(R.string.spacepro_gov_task_trust_revoke_confirm),
                                targetDetail = taskConfirmDetail,
                                controlsBusy = controlsBusy || rowUnverified,
                                onConfirm = {
                                    onConfirmingTaskTrustChange(null)
                                    actions.onRevokeTaskTrust(
                                        item.key,
                                        item,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                    )
                                },
                                onCancel = { onConfirmingTaskTrustChange(null) },
                            )
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun StandingAuthorizationCard(
    grant: StandingAuthorization,
    confirming: Boolean,
    controlsBusy: Boolean,
    onRequestRevoke: () -> Unit,
    onConfirmRevoke: () -> Unit,
    onCancelRevoke: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val allChatsLabel = stringResource(R.string.spacepro_gov_standing_all_chats)
    val headline = SpatialAssistantGovernanceModel.formatStandingHeadline(grant, allChatsLabel)
    var scopeExpanded by remember(grant.id) { mutableStateOf(false) }
    var headlineOverflow by remember(grant.id, headline) { mutableStateOf(false) }
    var quoteOverflow by remember(grant.id, grant.quote) { mutableStateOf(false) }
    var scopeOverflow by remember(grant.id, grant.directory, grant.messages, grant.actions, grant.conditions) {
        mutableStateOf(false)
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        // R36-P2-15: Enforce >= 16 dp separation between stacked control rows inside governance cards!
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = headline,
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = if (scopeExpanded) Int.MAX_VALUE else 1,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { layoutResult ->
                    if (!scopeExpanded) headlineOverflow = layoutResult.hasVisualOverflow
                },
                modifier = Modifier.weight(1f),
            )
            if (grant.isAgentCommunication) {
                GovernanceBadgePill(
                    text = stringResource(R.string.spacepro_gov_badge_delegated_comm),
                    containerColor = palette.selectedSurface,
                    contentColor = palette.strongAccentInk,
                )
            }
            if (grant.reversible) {
                GovernanceBadgePill(
                    text = stringResource(R.string.spacepro_gov_badge_reversible),
                    containerColor = palette.readingInset,
                    contentColor = palette.secondaryInk,
                )
            }
        }
        val quote = SpatialAssistantGovernanceModel.sanitizeUnboundedDetail(grant.quote)
        if (quote != null) {
            Text(
                text = quote,
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
                maxLines = if (scopeExpanded) Int.MAX_VALUE else 2,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { layoutResult ->
                    if (!scopeExpanded) quoteOverflow = layoutResult.hasVisualOverflow
                },
            )
        }
        // P2-14 / R24-P2-6 / R27-P2-5: Preserve exact untruncated, whitespace-sensitive directory paths,
        // targets, actions, conditions, and recipients so similar standing grants stay distinguishable before revocation!
        val identityUserLabel = stringResource(R.string.spacepro_gov_outbound_identity_user)
        val identityBotLabel = stringResource(R.string.spacepro_gov_outbound_identity_bot)
        val allowGroupsLabel = stringResource(R.string.spacepro_gov_standing_allow_groups)
        val allowEveryoneLabel = stringResource(R.string.spacepro_gov_standing_allow_everyone)
        val computerFmt = stringResource(R.string.spacepro_gov_standing_computer_fmt, "%s")
        val identityFmt = stringResource(R.string.spacepro_gov_standing_identity_fmt, "%s")
        val scenarioFmt = stringResource(R.string.spacepro_gov_standing_scenario_fmt, "%s")
        val delegatedFmt = stringResource(R.string.spacepro_gov_standing_delegated_fmt, "%s")
        val taskFmt = stringResource(R.string.spacepro_gov_standing_task_fmt, "%s")
        val recipientsFmt = stringResource(R.string.spacepro_gov_standing_recipients_fmt, "%s")
        val expiresFmt = stringResource(R.string.spacepro_gov_standing_expires_fmt, "%s")
        val scopeParts = SpatialAssistantGovernanceModel.formatStandingScopeParts(
            grant = grant,
            allChatsLabel = allChatsLabel,
            identityUserLabel = identityUserLabel,
            identityBotLabel = identityBotLabel,
            allowGroupsLabel = allowGroupsLabel,
            allowEveryoneLabel = allowEveryoneLabel,
            formatComputer = { computerFmt.replaceFirst("%s", it) },
            formatIdentity = { identityFmt.replaceFirst("%s", it) },
            formatScenario = { scenarioFmt.replaceFirst("%s", it) },
            formatDelegated = { delegatedFmt.replaceFirst("%s", it) },
            formatTask = { taskFmt.replaceFirst("%s", it) },
            formatRecipients = { recipientsFmt.replaceFirst("%s", it) },
            formatExpires = { expiresFmt.replaceFirst("%s", it) },
        )
        val scopeText = scopeParts.joinToString(" · ")
        if (scopeText.isNotEmpty()) {
            Text(
                text = scopeText,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
                maxLines = if (scopeExpanded) Int.MAX_VALUE else 3,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { layoutResult ->
                    if (!scopeExpanded) scopeOverflow = layoutResult.hasVisualOverflow
                },
            )
        }
        // R25-P2-4 / R26-P2-4: Offer expand/collapse on actual visual overflow (CJK / badges / large fonts) OR long content!
        val anyVisualOverflow = headlineOverflow || quoteOverflow || scopeOverflow
        if (scopeExpanded || SpatialAssistantGovernanceModel.needsStandingDetailExpansion(headline, quote, scopeText, anyVisualOverflow)) {
            GovernanceActionPill(
                label = stringResource(
                    if (scopeExpanded) R.string.spacepro_gov_show_less else R.string.spacepro_gov_show_more,
                ),
                onClick = { scopeExpanded = !scopeExpanded },
                tone = GovernancePillTone.Neutral,
                compact = true,
            )
        }
        if (confirming) {
            RevokeConfirmRow(
                message = stringResource(R.string.spacepro_gov_standing_revoke_confirm),
                targetDetail = SpatialAssistantGovernanceModel.formatStandingConfirmDetail(headline, quote, scopeText, grant.id),
                controlsBusy = controlsBusy,
                onConfirm = onConfirmRevoke,
                onCancel = onCancelRevoke,
            )
        } else {
            GovernanceActionPill(
                label = stringResource(R.string.spacepro_gov_revoke_cta),
                onClick = onRequestRevoke,
                enabled = !controlsBusy,
                tone = GovernancePillTone.DangerSubtle,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
        }
    }
}

@Composable
private fun RevokeConfirmRow(
    message: String,
    controlsBusy: Boolean,
    onConfirm: () -> Unit,
    onCancel: () -> Unit,
    targetDetail: String? = null,
) {
    val palette = LocalSpatialPalette.current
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
            text = message,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
        )
        if (!targetDetail.isNullOrBlank()) {
            Text(
                text = targetDetail,
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = PicoTheme.colorScheme.labelPrimary,
            )
        }
        // R29-P2-12: Sensitive confirmations enforce 56 dp compact targets and 24 dp destructive separation.
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            GovernanceActionPill(
                label = stringResource(R.string.spacepro_gov_revoke_confirm_cta),
                onClick = onConfirm,
                enabled = !controlsBusy,
                tone = GovernancePillTone.DangerSolid,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
            GovernanceActionPill(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !controlsBusy,
                tone = GovernancePillTone.Neutral,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OutboundAndExtensionsTabBody(
    hubGen: Long,
    activeSession: Session?,
    installedExtensions: List<HubExtension>,
    extensionsAuthoritative: Boolean,
    govState: SpatialAssistantGovernanceState,
    controlsBusy: Boolean,
    sessionWriteBlocked: Boolean,
    conversationContradicted: Boolean,
    extensionTrustOwnerObsolete: Boolean,
    actions: AssistantGovernanceActions,
) {
    val palette = LocalSpatialPalette.current
    val hasActiveSession = activeSession != null
    val conversationScopeLabel = SpatialAssistantGovernanceModel.formatConversationScopeLabel(
        session = activeSession,
        loadedSessionKey = govState.loadedSessionKey,
    )
    val conversationTargetBanner = conversationScopeLabel?.let {
        stringResource(R.string.spacepro_gov_conv_target_fmt, it)
    }
    val okBg = if (palette.isDark) Color(0xFF1F3B2B) else Color(0xFFE1F5E8)
    val okFg = if (palette.isDark) Color(0xFF7BE0A0) else Color(0xFF156E37)

    // 1. Outbound Messages & Agent Communication Policy
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        // R36-P2-15: Enforce >= 16 dp separation between stacked control rows inside governance cards!
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_outbound_title),
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        // R23-P2-5: Keep retained outbound-unverified warning & explanation visible even when outbound == null
        // (e.g., after same-owner rediscovery with rotated epoch and outbound 503 or 403)!
        if (govState.outboundStateUnverified && govState.outbound == null) {
            GovernanceBadgePill(
                text = stringResource(R.string.spacepro_gov_outbound_comm_unverified),
                containerColor = palette.dangerContainer,
                contentColor = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
            )
            Text(
                text = stringResource(R.string.spacepro_gov_outbound_unverified_hint),
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
            )
        }
        when (SpatialAssistantGovernanceModel.resolveOutboundDisplayKind(govState)) {
            SpatialOutboundDisplayKind.Forbidden -> Text(
                text = stringResource(R.string.spacepro_gov_err_forbidden),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            SpatialOutboundDisplayKind.ErrorRetry, SpatialOutboundDisplayKind.UnverifiedRetry ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            SpatialOutboundDisplayKind.Unsupported -> Text(
                text = stringResource(R.string.spacepro_gov_outbound_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            SpatialOutboundDisplayKind.Loaded -> {
                val outbound = govState.outbound ?: return@Column
                val identityLabel = if (outbound.identity == "user") {
                    stringResource(R.string.spacepro_gov_outbound_identity_user)
                } else {
                    stringResource(R.string.spacepro_gov_outbound_identity_bot)
                }
                // R37-P2-10: Treat a failed same-manager outbound refresh (`outboundError != null`) as unverified so
                // stale On/Off state is never presented as verified and directional writes remain disabled until retry succeeds!
                val outboundStaleOrUnverified = govState.outboundStateUnverified || govState.outboundError != null
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_outbound_identity_fmt, identityLabel),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        modifier = Modifier.weight(1f),
                    )
                    GovernanceBadgePill(
                        text = stringResource(
                            when {
                                outboundStaleOrUnverified -> R.string.spacepro_gov_outbound_comm_unverified
                                outbound.agentCommunication -> R.string.spacepro_gov_outbound_comm_on
                                else -> R.string.spacepro_gov_outbound_comm_off
                            },
                        ),
                        containerColor = when {
                            outboundStaleOrUnverified -> palette.dangerContainer
                            outbound.agentCommunication -> okBg
                            else -> palette.readingInset
                        },
                        contentColor = when {
                            outboundStaleOrUnverified -> if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent
                            outbound.agentCommunication -> okFg
                            else -> palette.secondaryInk
                        },
                    )
                }
                if (outboundStaleOrUnverified) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_outbound_unverified_hint),
                        style = spatialMetaStyle(),
                        color = palette.strongAccentInk,
                    )
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                }
                Text(
                    text = stringResource(R.string.spacepro_gov_outbound_desc),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    GovernanceActionPill(
                        label = stringResource(
                            if (outbound.agentCommunication) {
                                R.string.spacepro_gov_outbound_disable_cta
                            } else {
                                R.string.spacepro_gov_outbound_enable_cta
                            },
                        ),
                        onClick = {
                            actions.onSetAgentCommunication(
                                !outbound.agentCommunication,
                                SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                hubGen,
                            )
                        },
                        enabled = !controlsBusy && !outboundStaleOrUnverified,
                        tone = if (outbound.agentCommunication) GovernancePillTone.Neutral else GovernancePillTone.Primary,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                    if (!outbound.approvalId.isNullOrBlank()) {
                        GovernanceActionPill(
                            label = stringResource(
                                if (govState.outboundPolling) {
                                    R.string.spacepro_gov_outbound_checking
                                } else {
                                    R.string.spacepro_gov_outbound_check_approval_cta
                                },
                            ),
                            onClick = {
                                actions.onCheckOutboundApproval(
                                    SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                    hubGen,
                                )
                            },
                            enabled = !controlsBusy && !govState.outboundStateUnverified,
                            tone = GovernancePillTone.Primary,
                            compact = true,
                            minHeight = SpatialTokens.CompactHitMin,
                        )
                    }
                }
                if (!outbound.approvalId.isNullOrBlank() || govState.outboundApprovalStatus == OutboundApprovalStatus.Pending) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_outbound_approval_hint),
                        style = spatialMetaStyle(),
                        color = palette.strongAccentInk,
                    )
                }
            }
        }
    }

    // 2. Conversation-level Sensitive Information Categories (P2-10)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        // R36-P2-15: Enforce >= 16 dp separation between stacked control rows inside governance cards!
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_conv_cats_title),
            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        if (hasActiveSession && conversationTargetBanner != null) {
            Text(
                text = conversationTargetBanner,
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
                maxLines = 1,
                softWrap = false,
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
            )
        }
        Text(
            text = stringResource(R.string.spacepro_gov_conv_cats_desc),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
        )
        when {
            !hasActiveSession -> Text(
                text = stringResource(R.string.spacepro_gov_conv_cats_no_session),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            conversationContradicted -> {
                Text(
                    text = stringResource(R.string.spacepro_gov_conversation_scope_conflict),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            }
            govState.conversationCategoriesForbidden -> Text(
                text = stringResource(R.string.spacepro_gov_err_forbidden),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            govState.conversationCategoriesError != null && govState.conversationCategories == null ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            !govState.conversationCategoriesSupported || govState.conversationCategories == null -> Text(
                text = stringResource(R.string.spacepro_gov_conv_cats_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                val cc = govState.conversationCategories
                val activeSet = remember(cc.categories) { cc.categories.toSet() }
                val floorSet = remember(cc.floor) { cc.floor.toSet() }
                if (floorSet.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_conv_cats_floor_hint),
                        style = spatialMetaStyle(),
                        color = palette.strongAccentInk,
                    )
                }
                val floorBadgeText = stringResource(R.string.spacepro_gov_conv_cats_floor_badge)
                // R35-P2-18: Enforce 56 dp compact hit targets & 16 dp separation for sensitive-category controls!
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    SpatialAssistantGovernanceModel.DISPLAY_INFO_CATEGORIES.forEach { cat ->
                        val isActive = cat in activeSet
                        val isFloor = cat in floorSet
                        val baseLabel = localizedInfoCategoryLabel(cat)
                        val pillLabel = if (isFloor) "$baseLabel · $floorBadgeText" else baseLabel
                        GovernanceActionPill(
                            label = pillLabel,
                            onClick = {
                                if (!isFloor) {
                                    actions.onChangeConversationCategory(
                                        cat,
                                        !isActive,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                    )
                                }
                            },
                            enabled = !sessionWriteBlocked && !isFloor,
                            tone = if (isActive) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                            isSelected = isActive,
                            compact = true,
                            minHeight = SpatialTokens.CompactHitMin,
                        )
                    }
                }
                val restorable = cc.removed.filter { it !in activeSet }
                if (restorable.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_conv_cats_removed_title),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        restorable.forEach { cat ->
                            GovernanceActionPill(
                                label = stringResource(
                                    R.string.spacepro_gov_conv_cats_restore_fmt,
                                    localizedInfoCategoryLabel(cat),
                                ),
                                onClick = {
                                    actions.onChangeConversationCategory(
                                        cat,
                                        true,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                    )
                                },
                                enabled = !sessionWriteBlocked,
                                tone = GovernancePillTone.Neutral,
                                compact = true,
                                minHeight = SpatialTokens.CompactHitMin,
                            )
                        }
                    }
                }
            }
        }
    }

    // 3. Extension Trust (always scoped to default manager `forManager(null)`)
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Text(
            text = stringResource(R.string.spacepro_gov_ext_trust_title, govState.extensionTrusts.size),
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.secondaryInk,
        )
        Text(
            text = stringResource(R.string.spacepro_gov_ext_trust_scope_hint),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        when {
            govState.extensionTrustForbidden -> Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_gov_err_forbidden),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                if (!govState.extensionTrustOwnerChecked) {
                    GovernanceActionPill(
                        label = stringResource(R.string.spacepro_gov_retry_cta),
                        onClick = { actions.onRefresh(hubGen) },
                        enabled = !controlsBusy,
                        tone = GovernancePillTone.Neutral,
                        compact = true,
                    )
                }
            }
            extensionTrustOwnerObsolete && govState.loading -> Text(
                text = stringResource(R.string.spacepro_gov_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            extensionTrustOwnerObsolete || (govState.extensionTrustError != null && govState.extensionTrusts.isEmpty()) ->
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
            !govState.extensionTrustSupported -> Text(
                text = stringResource(R.string.spacepro_gov_ext_trust_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            else -> {
                val extControlsBusy = controlsBusy || govState.extensionTrustSnapshotIncomplete
                // R17 P2-12 / R22-P1-2 / R36-P1-1 / R40-P1-4: Bind Owner confirmation to prompt-time verified
                // live package identity (`GET /api/v1/extensions/{id}/-/`) in coordinator state; invalidate on any drift!
                val reconciledConfirmTarget = SpatialAssistantGovernanceModel.reconcileConfirmingOwnerTarget(
                    confirming = govState.pendingOwnerConfirmation,
                    currentOwner = govState.extensionTrustManagerId,
                    extensionTrusts = govState.extensionTrusts,
                    installedExtensions = installedExtensions,
                    defaultRevision = govState.extensionTrustDefaultRevision,
                    snapshotIncomplete = govState.extensionTrustSnapshotIncomplete,
                    locallyUninstalledExtensionIds = govState.locallyUninstalledExtensionIds,
                    extensionsAuthoritative = extensionsAuthoritative,
                )
                val localizedCategoryLabels = SpatialAssistantGovernanceModel.DISPLAY_INFO_CATEGORIES.associateWith { cat ->
                    localizedInfoCategoryLabel(cat)
                }
                val ownerCategoryListLabel = SpatialAssistantGovernanceModel.formatOwnerDisclosureCategories(
                    labelForCategory = { cat -> localizedCategoryLabels[cat] ?: cat },
                    separator = stringResource(R.string.spacepro_gov_list_separator),
                )
                val ownerConfirmDisclosure = stringResource(
                    R.string.spacepro_gov_ext_owner_confirm_note,
                    ownerCategoryListLabel,
                )
                LaunchedEffect(
                    govState.pendingOwnerConfirmation,
                    reconciledConfirmTarget,
                    hubGen,
                ) {
                    if (govState.pendingOwnerConfirmation != null && reconciledConfirmTarget == null) {
                        actions.onCancelOwnerConfirmation(hubGen)
                    }
                }
                if (govState.extensionTrustSnapshotIncomplete) {
                    GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
                }
                if (govState.extensionTrusts.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_ext_trust_empty),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                } else {
                    govState.extensionTrusts.forEach { ext ->
                        val matchingInstalled = installedExtensions.firstOrNull { inst ->
                            inst.id == ext.extension &&
                                (inst.manager.isNullOrBlank() ||
                                    (govState.extensionTrustManagerId != null &&
                                        SpatialAssistantGovernanceModel.normalizeManager(inst.manager) == govState.extensionTrustManagerId))
                        }
                        val cardInstallFp = matchingInstalled?.let(SpatialExtensionInstallFingerprint::from)
                        // R37-P1-1: Privilege widening on configured rows (Owner promotion & category grant) requires
                        // affirmative authoritative installation membership + non-null fingerprint; revocations stay independent!
                        val canWidenPrivileges = extensionsAuthoritative &&
                            cardInstallFp != null &&
                            !govState.extensionTrustSnapshotIncomplete &&
                            ext.extension !in govState.locallyUninstalledExtensionIds
                        val isConfirmingThisRow = canWidenPrivileges && reconciledConfirmTarget?.let { target ->
                            target.configured &&
                                target.extensionId == ext.extension &&
                                target.owner == govState.extensionTrustManagerId &&
                                target.trustRevision?.takeIf(String::isNotBlank) == ext.revision?.takeIf(String::isNotBlank) &&
                                target.installFingerprint != null &&
                                target.installFingerprint.copy(liveIdentity = null) == cardInstallFp
                        } == true
                        val confirmedLive = if (isConfirmingThisRow) reconciledConfirmTarget.confirmedLiveIdentity else null
                        ExtensionTrustCard(
                            item = ext,
                            supportsGrantPatch = govState.extensionTrustSupportsGrantPatch,
                            controlsBusy = extControlsBusy,
                            canWidenPrivileges = canWidenPrivileges,
                            confirmingOwner = isConfirmingThisRow,
                            confirmingOwnerLoading = isConfirmingThisRow && govState.ownerConfirmationLoading,
                            confirmedLiveIdentity = confirmedLive,
                            ownerConfirmDisclosure = ownerConfirmDisclosure,
                            onRequestPromoteOwner = {
                                if (canWidenPrivileges) {
                                    actions.onPrepareOwnerConfirmation(
                                        ext.extension,
                                        true,
                                        ext.revision,
                                        govState.extensionTrustManagerId,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                        cardInstallFp,
                                    )
                                }
                            },
                            onCancelPromoteOwner = {
                                actions.onCancelOwnerConfirmation(hubGen)
                            },
                            onChangeTrustLevel = { nextTrust ->
                                if (nextTrust == ExtensionTrust.OWNER) {
                                    val confirmed = SpatialAssistantGovernanceModel.reconcileConfirmingOwnerTarget(
                                        confirming = govState.pendingOwnerConfirmation,
                                        currentOwner = govState.extensionTrustManagerId,
                                        extensionTrusts = govState.extensionTrusts,
                                        installedExtensions = installedExtensions,
                                        defaultRevision = govState.extensionTrustDefaultRevision,
                                        snapshotIncomplete = govState.extensionTrustSnapshotIncomplete,
                                        locallyUninstalledExtensionIds = govState.locallyUninstalledExtensionIds,
                                        extensionsAuthoritative = extensionsAuthoritative,
                                    )
                                    if (confirmed == null ||
                                        !confirmed.configured ||
                                        confirmed.extensionId != ext.extension ||
                                        confirmed.confirmedLiveIdentity == null ||
                                        confirmed.installFingerprint?.liveIdentity == null
                                    ) {
                                        actions.onCancelOwnerConfirmation(hubGen)
                                        return@ExtensionTrustCard
                                    }
                                    actions.onSetExtensionTrustLevel(
                                        confirmed.extensionId,
                                        ExtensionTrust.OWNER,
                                        confirmed.trustRevision,
                                        confirmed.owner,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                        confirmed.installFingerprint,
                                    )
                                } else {
                                    actions.onCancelOwnerConfirmation(hubGen)
                                    actions.onSetExtensionTrustLevel(
                                        ext.extension,
                                        nextTrust,
                                        ext.revision,
                                        govState.extensionTrustManagerId,
                                        SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                        hubGen,
                                        null,
                                    )
                                }
                            },
                            onToggleCategory = { cat, grant ->
                                actions.onToggleExtensionCategory(
                                    ext.extension,
                                    cat,
                                    grant,
                                    ext.revision,
                                    govState.extensionTrustManagerId,
                                    SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                    hubGen,
                                    if (grant) cardInstallFp else null,
                                )
                            },
                        )
                    }
                }
                // P1-2 / P2-11: Offer unconfigured extensions ONLY when the full authoritative trust snapshot
                // is loaded (never while extensionTrustSnapshotIncomplete is true after a write over early 404).
                val configuredIds = remember(govState.extensionTrusts) {
                    govState.extensionTrusts.mapTo(HashSet()) { it.extension }
                }
                val trustOwnerId = govState.extensionTrustManagerId
                val unconfigured = remember(
                    installedExtensions,
                    extensionsAuthoritative,
                    configuredIds,
                    trustOwnerId,
                    govState.extensionTrustSnapshotIncomplete,
                    govState.locallyUninstalledExtensionIds,
                ) {
                    if (govState.extensionTrustSnapshotIncomplete || !extensionsAuthoritative) {
                        emptyList()
                    } else {
                        installedExtensions.filter { ext ->
                            val matchesOwner = ext.manager.isNullOrBlank() ||
                                (trustOwnerId != null && ext.manager == trustOwnerId)
                            matchesOwner &&
                                ext.id.isNotBlank() &&
                                SpatialAssistantGovernanceModel.normalizePathSegmentId(ext.id) != null &&
                                ext.id !in configuredIds &&
                                ext.id !in govState.locallyUninstalledExtensionIds
                        }.distinctBy { it.id }
                    }
                }
                val canCreateVersionedTrust = !govState.extensionTrustDefaultRevision.isNullOrBlank()
                if (unconfigured.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_ext_unconfigured_title),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.secondaryInk,
                    )
                    unconfigured.forEach { ext ->
                        val (distinctTitle, safeId) = SpatialAssistantGovernanceModel.formatUnconfiguredExtensionLabels(ext.name, ext.id)
                        val extFp = SpatialExtensionInstallFingerprint.from(ext)
                        val confirmingUnconfiguredOwner = reconciledConfirmTarget?.let { target ->
                            !target.configured &&
                                target.extensionId == ext.id &&
                                target.owner == govState.extensionTrustManagerId &&
                                target.trustRevision?.takeIf(String::isNotBlank) == govState.extensionTrustDefaultRevision?.takeIf(String::isNotBlank) &&
                                target.installFingerprint?.copy(liveIdentity = null) == extFp
                        } == true
                        val unconfiguredLiveId = if (confirmingUnconfiguredOwner) reconciledConfirmTarget.confirmedLiveIdentity else null
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.readingInset)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = 12.dp, vertical = 10.dp),
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            ) {
                                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                    // R21-P2-14 / R22-P2-7 / R23-P2-6 / R24-P2-5: Render distinct display title on 1 line, and ALWAYS
                                    // render full unwrapped, non-ellipsized extension ID (up to 200 chars) in a horizontally scrollable row!
                                    if (distinctTitle != null) {
                                        Text(
                                            text = distinctTitle,
                                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                            color = PicoTheme.colorScheme.labelPrimary,
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                        if (safeId.isNotEmpty()) {
                                            Text(
                                                text = safeId,
                                                style = spatialMetaStyle(),
                                                color = palette.secondaryInk,
                                                maxLines = 1,
                                                softWrap = false,
                                                modifier = Modifier
                                                    .fillMaxWidth()
                                                    .horizontalScroll(rememberScrollState()),
                                            )
                                        }
                                    } else {
                                        Text(
                                            text = safeId,
                                            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                            color = PicoTheme.colorScheme.labelPrimary,
                                            maxLines = 1,
                                            softWrap = false,
                                            modifier = Modifier
                                                .fillMaxWidth()
                                                .horizontalScroll(rememberScrollState()),
                                        )
                                    }
                                }
                                GovernanceActionPill(
                                    label = stringResource(R.string.spacepro_gov_ext_configure_third_party),
                                    onClick = {
                                        actions.onCancelOwnerConfirmation(hubGen)
                                        if (ext.id in govState.locallyUninstalledExtensionIds || installedExtensions.none { it.id == ext.id }) {
                                            return@GovernanceActionPill
                                        }
                                        actions.onSaveExtensionTrust(
                                            ext.id,
                                            ExtensionTrust.THIRD_PARTY,
                                            emptyList(),
                                            govState.extensionTrustDefaultRevision,
                                            govState.extensionTrustManagerId,
                                            SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                            hubGen,
                                            extFp,
                                        )
                                    },
                                    enabled = !extControlsBusy && canCreateVersionedTrust,
                                    tone = GovernancePillTone.Neutral,
                                    compact = true,
                                    minHeight = SpatialTokens.CompactHitMin,
                                )
                                GovernanceActionPill(
                                    label = stringResource(R.string.spacepro_gov_ext_configure_owner),
                                    onClick = {
                                        actions.onPrepareOwnerConfirmation(
                                            ext.id,
                                            false,
                                            govState.extensionTrustDefaultRevision,
                                            govState.extensionTrustManagerId,
                                            SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                            hubGen,
                                            extFp,
                                        )
                                    },
                                    enabled = !extControlsBusy && canCreateVersionedTrust,
                                    tone = if (confirmingUnconfiguredOwner) GovernancePillTone.DangerSubtle else GovernancePillTone.Primary,
                                    compact = true,
                                    minHeight = SpatialTokens.CompactHitMin,
                                )
                            }
                            if (confirmingUnconfiguredOwner) {
                                // R21-P2-14 / R22-P2-7 / R40-P1-4: Always show full non-truncated extension ID AND verified package identity!
                                if (safeId.isNotEmpty()) {
                                    Text(
                                        text = stringResource(R.string.spacepro_gov_ext_owner_confirm_id_fmt, safeId),
                                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                        color = PicoTheme.colorScheme.labelPrimary,
                                    )
                                }
                                if (govState.ownerConfirmationLoading) {
                                    Text(
                                        text = stringResource(R.string.spacepro_gov_ext_owner_verifying),
                                        style = spatialMetaStyle(),
                                        color = palette.secondaryInk,
                                    )
                                } else {
                                    val liveMeta = unconfiguredLiveId?.let { live ->
                                        listOfNotNull(
                                            live.publisher?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                                            live.origin?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                                            live.version?.let { "v$it" },
                                            live.kind?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                                        ).joinToString(" · ").takeIf(String::isNotBlank)
                                    }
                                    if (liveMeta != null) {
                                        Text(
                                            text = stringResource(R.string.spacepro_gov_ext_owner_confirm_meta_fmt, liveMeta),
                                            style = spatialMetaStyle(),
                                            color = palette.secondaryInk,
                                        )
                                    }
                                }
                                Text(
                                    text = ownerConfirmDisclosure,
                                    style = spatialMetaStyle(),
                                    color = palette.strongAccentInk,
                                )
                                // R29-P2-12 / R36-P1-1 / R40-P1-4: Sensitive Owner confirmations enforce 56 dp compact targets,
                                // 24 dp separation, and prompt-time live package identity verification!
                                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                                    GovernanceActionPill(
                                        label = stringResource(R.string.spacepro_gov_ext_owner_confirm_cta),
                                        onClick = {
                                            val confirmed = SpatialAssistantGovernanceModel.reconcileConfirmingOwnerTarget(
                                                confirming = govState.pendingOwnerConfirmation,
                                                currentOwner = govState.extensionTrustManagerId,
                                                extensionTrusts = govState.extensionTrusts,
                                                installedExtensions = installedExtensions,
                                                defaultRevision = govState.extensionTrustDefaultRevision,
                                                snapshotIncomplete = govState.extensionTrustSnapshotIncomplete,
                                                locallyUninstalledExtensionIds = govState.locallyUninstalledExtensionIds,
                                                extensionsAuthoritative = extensionsAuthoritative,
                                            )
                                            if (confirmed == null ||
                                                confirmed.configured ||
                                                confirmed.extensionId != ext.id ||
                                                confirmed.confirmedLiveIdentity == null ||
                                                confirmed.installFingerprint?.liveIdentity == null
                                            ) {
                                                actions.onCancelOwnerConfirmation(hubGen)
                                                return@GovernanceActionPill
                                            }
                                            actions.onSaveExtensionTrust(
                                                confirmed.extensionId,
                                                ExtensionTrust.OWNER,
                                                emptyList(),
                                                confirmed.trustRevision,
                                                confirmed.owner,
                                                SpatialGovernanceScopeToken(govState.loadedManager, govState.loadedPinnedManager, govState.loadedSessionKey),
                                                hubGen,
                                                confirmed.installFingerprint,
                                            )
                                        },
                                        enabled = !extControlsBusy &&
                                            canCreateVersionedTrust &&
                                            extensionsAuthoritative &&
                                            !govState.ownerConfirmationLoading &&
                                            unconfiguredLiveId != null,
                                        tone = GovernancePillTone.DangerSolid,
                                        compact = true,
                                        minHeight = SpatialTokens.CompactHitMin,
                                    )
                                    GovernanceActionPill(
                                        label = stringResource(R.string.spacepro_cancel),
                                        onClick = { actions.onCancelOwnerConfirmation(hubGen) },
                                        enabled = !extControlsBusy,
                                        tone = GovernancePillTone.Neutral,
                                        compact = true,
                                        minHeight = SpatialTokens.CompactHitMin,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ExtensionTrustCard(
    item: SpatialExtensionTrustItem,
    supportsGrantPatch: Boolean,
    controlsBusy: Boolean,
    canWidenPrivileges: Boolean,
    confirmingOwner: Boolean,
    confirmingOwnerLoading: Boolean,
    confirmedLiveIdentity: persona.spacepro.state.SpatialLiveExtensionIdentity?,
    ownerConfirmDisclosure: String,
    onRequestPromoteOwner: () -> Unit,
    onCancelPromoteOwner: () -> Unit,
    onChangeTrustLevel: (trust: String) -> Unit,
    onToggleCategory: (category: String, grant: Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val grantedSet = remember(item.categories) { item.categories.toSet() }
    val safeExtId = SpatialAssistantGovernanceModel.sanitizeExtensionId(item.extension) ?: ""
    val hasAuthoritativeRev = !item.revision.isNullOrBlank()
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 12.dp),
        // R36-P2-15: Enforce >= 16 dp separation between stacked control rows inside governance cards!
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = safeExtId,
                style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.weight(1f),
            )
            GovernanceBadgePill(
                text = stringResource(
                    if (item.owner) R.string.spacepro_gov_ext_owner_badge else R.string.spacepro_gov_ext_third_party_badge,
                ),
                containerColor = if (item.owner) palette.selectedSurface else palette.readingInset,
                contentColor = if (item.owner) palette.strongAccentInk else palette.secondaryInk,
            )
        }

        // Owner vs Third-party toggle (promoting to Owner requires an authoritative revision & explicit disclosure!)
        // R35-P2-18: Enforce 56 dp compact hit targets & 16 dp spacing on sensitive trust-level toggles!
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
            GovernanceActionPill(
                label = stringResource(R.string.spacepro_gov_ext_owner_badge),
                onClick = { if (!item.owner && canWidenPrivileges) onRequestPromoteOwner() },
                enabled = !controlsBusy && (item.owner || (hasAuthoritativeRev && canWidenPrivileges)),
                tone = when {
                    item.owner -> GovernancePillTone.Primary
                    confirmingOwner -> GovernancePillTone.DangerSubtle
                    else -> GovernancePillTone.Neutral
                },
                isSelected = item.owner,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
            GovernanceActionPill(
                label = stringResource(R.string.spacepro_gov_ext_third_party_badge),
                onClick = {
                    if (item.owner) {
                        onChangeTrustLevel(ExtensionTrust.THIRD_PARTY)
                    } else if (confirmingOwner) {
                        onCancelPromoteOwner()
                    }
                },
                // R23-P1-4: Revisionless downgrade is only safe when no retained categories can be restored!
                enabled = !controlsBusy && (!item.owner || hasAuthoritativeRev || item.categories.isEmpty()),
                tone = if (!item.owner) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                isSelected = !item.owner,
                compact = true,
                minHeight = SpatialTokens.CompactHitMin,
            )
        }

        if (!item.owner && confirmingOwner) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.readingInset)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (safeExtId.isNotEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_ext_owner_confirm_id_fmt, safeExtId),
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                }
                if (confirmingOwnerLoading) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_ext_owner_verifying),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                } else {
                    val liveMeta = confirmedLiveIdentity?.let { live ->
                        listOfNotNull(
                            live.publisher?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                            live.origin?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                            live.version?.let { "v$it" },
                            live.kind?.let(SpatialAssistantGovernanceModel::sanitizeDetail),
                        ).joinToString(" · ").takeIf(String::isNotBlank)
                    }
                    if (liveMeta != null) {
                        Text(
                            text = stringResource(R.string.spacepro_gov_ext_owner_confirm_meta_fmt, liveMeta),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    }
                }
                Text(
                    text = ownerConfirmDisclosure,
                    style = spatialMetaStyle(),
                    color = palette.strongAccentInk,
                )
                // R29-P2-12 / R40-P1-4: Sensitive Owner confirmations enforce 56 dp compact targets, 24 dp separation,
                // and require prompt-time live package identity verification before enabling Confirm.
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                    GovernanceActionPill(
                        label = stringResource(R.string.spacepro_gov_ext_owner_confirm_cta),
                        onClick = { onChangeTrustLevel(ExtensionTrust.OWNER) },
                        enabled = !controlsBusy &&
                            hasAuthoritativeRev &&
                            canWidenPrivileges &&
                            !confirmingOwnerLoading &&
                            confirmedLiveIdentity != null,
                        tone = GovernancePillTone.DangerSolid,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                    GovernanceActionPill(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = onCancelPromoteOwner,
                        enabled = !controlsBusy,
                        tone = GovernancePillTone.Neutral,
                        compact = true,
                        minHeight = SpatialTokens.CompactHitMin,
                    )
                }
            }
        }

        // P2-9: Explain effective access clearly when Owner is active so category toggles are never misleading.
        if (item.owner) {
            Text(
                text = stringResource(R.string.spacepro_gov_ext_owner_note),
                style = spatialMetaStyle(),
                color = palette.strongAccentInk,
            )
        }

        // Canonical 5-category access pills (granting requires an authoritative revision; revoking without revision
        // is allowed via atomic PATCH or when full PUT leaves Third-party with empty categories — R23-P1-4!)
        // R35-P2-18: Enforce 56 dp compact hit targets & 16 dp separation for sensitive-category controls!
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            SpatialAssistantGovernanceModel.DISPLAY_INFO_CATEGORIES.forEach { cat ->
                val active = cat in grantedSet
                val canRevokeWithoutRev = supportsGrantPatch || (!item.owner && grantedSet.size <= 1)
                val canTapCategory = if (active) {
                    hasAuthoritativeRev || canRevokeWithoutRev
                } else {
                    hasAuthoritativeRev && canWidenPrivileges
                }
                GovernanceActionPill(
                    label = localizedInfoCategoryLabel(cat),
                    onClick = { onToggleCategory(cat, !active) },
                    enabled = !controlsBusy && canTapCategory,
                    tone = if (active) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                    isSelected = active,
                    compact = true,
                    minHeight = SpatialTokens.CompactHitMin,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SkillsTabBody(
    hubGen: Long,
    govState: SpatialAssistantGovernanceState,
    controlsBusy: Boolean,
    actions: AssistantGovernanceActions,
) {
    val palette = LocalSpatialPalette.current
    val skillsCatalog = govState.skills

    if (govState.skillsForbidden) {
        Text(
            text = stringResource(R.string.spacepro_gov_err_forbidden),
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    if (govState.skillsError != null && skillsCatalog == null) {
        GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = { actions.onRefresh(hubGen) })
        return
    }
    if (!govState.skillsSupported) {
        Text(
            text = stringResource(R.string.spacepro_gov_skills_unsupported),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }
    val safeReason = SpatialAssistantGovernanceModel.sanitizeDetail(govState.skillsUnavailableReason)
    if (safeReason != null) {
        Text(
            text = safeReason,
            style = spatialMetaStyle(),
            color = palette.dangerAccent,
        )
        return
    }
    if (skillsCatalog == null) {
        Text(
            text = stringResource(R.string.spacepro_gov_skills_empty),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        return
    }

    val scopeToken = SpatialGovernanceScopeToken(
        manager = govState.loadedManager,
        pinnedManager = govState.loadedPinnedManager,
        sessionKey = govState.loadedSessionKey,
    )
    val skillsMachineId = skillsCatalog.machineId.takeIf(String::isNotBlank)
    val visibleSkills = remember(skillsCatalog.skills, govState.skillsFilter, govState.skillsQuery) {
        SpatialAssistantGovernanceModel.visibleSkills(
            skills = skillsCatalog.skills,
            filter = govState.skillsFilter,
            query = govState.skillsQuery,
        )
    }
    val userCount = remember(skillsCatalog.skills) {
        skillsCatalog.skills.count { SpatialAssistantGovernanceModel.skillSourceKind(it) == SpatialSkillSourceKind.User }
    }
    val pluginCount = remember(skillsCatalog.skills) {
        skillsCatalog.skills.count { SpatialAssistantGovernanceModel.skillSourceKind(it) == SpatialSkillSourceKind.Plugin }
    }
    val builtinCount = remember(skillsCatalog.skills) {
        skillsCatalog.skills.count { SpatialAssistantGovernanceModel.skillSourceKind(it) == SpatialSkillSourceKind.Builtin }
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        val rawHost = skillsCatalog.machine?.takeIf(String::isNotBlank) ?: skillsCatalog.machineId
        val safeHost = SpatialAssistantGovernanceModel.sanitizeDetail(rawHost)
        if (safeHost != null) {
            Text(
                text = stringResource(R.string.spacepro_gov_skills_host_fmt, safeHost),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        // P2-11 / R37-P2-24: Native search box for filtering installed skills with >= 56 dp interactive hit target
        // directly on BasicTextField via decorationBox (never delegating padding/size to a non-interactive parent)!
        BasicTextField(
            value = govState.skillsQuery,
            onValueChange = { actions.onSetSkillsQuery(it, hubGen) },
            singleLine = true,
            textStyle = spatialMetaStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
            cursorBrush = SolidColor(palette.accent),
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
            decorationBox = { innerTextField ->
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    if (govState.skillsQuery.isEmpty()) {
                        Text(
                            text = stringResource(R.string.spacepro_gov_skills_search_hint),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    }
                    innerTextField()
                }
            },
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            SpatialSkillsFilter.entries.forEach { filter ->
                val isSel = govState.skillsFilter == filter
                val label = when (filter) {
                    SpatialSkillsFilter.All -> stringResource(R.string.spacepro_gov_skills_filter_all, skillsCatalog.skills.size)
                    SpatialSkillsFilter.User -> stringResource(R.string.spacepro_gov_skills_filter_user, userCount)
                    SpatialSkillsFilter.Plugin -> stringResource(R.string.spacepro_gov_skills_filter_plugin, pluginCount)
                    SpatialSkillsFilter.Builtin -> stringResource(R.string.spacepro_gov_skills_filter_builtin, builtinCount)
                }
                GovernanceActionPill(
                    label = label,
                    onClick = { actions.onSelectSkillsFilter(filter, hubGen) },
                    enabled = !controlsBusy,
                    tone = if (isSel) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                    isSelected = isSel,
                    compact = true,
                )
            }
        }
        if (visibleSkills.isEmpty()) {
            Text(
                text = stringResource(
                    if (govState.skillsQuery.isNotBlank()) R.string.spacepro_gov_skills_search_empty
                    else R.string.spacepro_gov_skills_empty,
                ),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            visibleSkills.forEach { skill ->
                val kind = SpatialAssistantGovernanceModel.skillSourceKind(skill)
                val badgeText = when (kind) {
                    SpatialSkillSourceKind.Builtin -> stringResource(R.string.spacepro_gov_skill_builtin_badge)
                    SpatialSkillSourceKind.Plugin -> stringResource(R.string.spacepro_gov_skill_plugin_badge)
                    SpatialSkillSourceKind.User -> stringResource(R.string.spacepro_gov_skill_user_badge)
                }
                val badgeBg = when (kind) {
                    SpatialSkillSourceKind.Builtin -> palette.readingInset
                    SpatialSkillSourceKind.Plugin -> if (palette.isDark) Color(0xFF283548) else Color(0xFFE3ECFA)
                    SpatialSkillSourceKind.User -> palette.selectedSurface
                }
                val badgeFg = when (kind) {
                    SpatialSkillSourceKind.Builtin -> palette.secondaryInk
                    SpatialSkillSourceKind.Plugin -> if (palette.isDark) Color(0xFFB7D4FF) else Color(0xFF1F4E99)
                    SpatialSkillSourceKind.User -> palette.strongAccentInk
                }
                val skillSource = SpatialAssistantGovernanceModel.normalizeSkillSource(skill.source)
                val selectedNormSource = SpatialAssistantGovernanceModel.normalizeSkillSource(govState.selectedSkillSource)
                val isSelected = govState.selectedSkillName == skill.name &&
                    (selectedNormSource == null ||
                        skillSource == null ||
                        selectedNormSource == skillSource)
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.controlFill)
                        .border(
                            width = 1.dp,
                            color = if (isSelected) palette.accent else palette.subtleBorder,
                            shape = RoundedCornerShape(SpatialTokens.ControlRadius),
                        )
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            text = SpatialAssistantGovernanceModel.sanitizeExactTarget(skill.name) ?: "",
                            style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                            color = PicoTheme.colorScheme.labelPrimary,
                            maxLines = 1,
                            softWrap = false,
                            modifier = Modifier
                                .weight(1f)
                                .horizontalScroll(rememberScrollState()),
                        )
                        GovernanceBadgePill(
                            text = badgeText,
                            containerColor = badgeBg,
                            contentColor = badgeFg,
                        )
                        GovernanceActionPill(
                            label = stringResource(
                                if (isSelected) R.string.spacepro_close else R.string.spacepro_gov_skill_inspect_cta,
                            ),
                            onClick = {
                                if (isSelected) {
                                    actions.onCloseSkillDetail(scopeToken, skillsMachineId, hubGen)
                                } else {
                                    actions.onLoadSkillDetail(
                                        skill.name,
                                        SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                                        scopeToken,
                                        skillsMachineId,
                                        hubGen,
                                    )
                                }
                            },
                            enabled = !controlsBusy,
                            tone = if (isSelected) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                            compact = true,
                        )
                    }
                    val desc = SpatialAssistantGovernanceModel.sanitizeDetail(skill.description)
                    if (desc != null) {
                        Text(
                            text = desc,
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (isSelected) {
                        SkillInspectionPanel(
                            skillName = skill.name,
                            requestedFile = govState.selectedSkillFile,
                            loading = govState.skillInspectionLoading,
                            inspection = govState.skillInspection?.takeIf { insp ->
                                val inspSource = SpatialAssistantGovernanceModel.normalizeSkillSource(insp.source)
                                insp.name == skill.name &&
                                    (inspSource == null ||
                                        skillSource == null ||
                                        inspSource == skillSource)
                            },
                            locallyTruncated = govState.skillInspectionLocallyTruncated,
                            error = govState.skillInspectionError,
                            errorDetail = govState.skillInspectionErrorDetail,
                            controlsBusy = controlsBusy,
                            onSelectFile = { nextFile ->
                                actions.onLoadSkillDetail(skill.name, nextFile, scopeToken, skillsMachineId, hubGen)
                            },
                            onRetry = {
                                // P3-3: Retry the exact failed requested file instead of the previous successful file.
                                actions.onLoadSkillDetail(skill.name, govState.selectedSkillFile, scopeToken, skillsMachineId, hubGen)
                            },
                        )
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SkillInspectionPanel(
    skillName: String,
    requestedFile: String,
    loading: Boolean,
    inspection: SpatialSkillInspection?,
    locallyTruncated: Boolean,
    error: SpatialAssistantGovernanceErrorKind?,
    errorDetail: String?,
    controlsBusy: Boolean,
    onSelectFile: (String) -> Unit,
    onRetry: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var contentExpanded by remember(skillName, inspection?.activeFile, requestedFile) { mutableStateOf(false) }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        when {
            loading -> Text(
                text = stringResource(R.string.spacepro_gov_skill_detail_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            error != null -> {
                GovernanceSectionErrorRow(controlsBusy = controlsBusy, onRetry = onRetry)
                SpatialAssistantGovernanceModel.sanitizeDetail(errorDetail)?.let { detail ->
                    Text(
                        text = detail,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            inspection != null -> {
                val safeBody = SpatialAssistantGovernanceModel.sanitizeMultilineContent(inspection.content)
                val lineCount = remember(safeBody) { safeBody.count { it == '\n' } + 1 }
                var hasVisualOverflow by remember(skillName, inspection.activeFile, requestedFile, safeBody) {
                    mutableStateOf(false)
                }
                val canExpand = lineCount > 24 || hasVisualOverflow
                val showTruncatedBadge = inspection.truncated || locallyTruncated || (!contentExpanded && canExpand)
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = SpatialAssistantGovernanceModel.sanitizeExactTarget(inspection.activeFile)
                            ?: SpatialAssistantGovernanceModel.SKILL_INSPECT_ENTRY,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.strongAccentInk,
                        maxLines = 1,
                        softWrap = false,
                        modifier = Modifier
                            .weight(1f)
                            .horizontalScroll(rememberScrollState()),
                    )
                    if (showTruncatedBadge) {
                        GovernanceBadgePill(
                            text = stringResource(R.string.spacepro_gov_skill_detail_truncated),
                            containerColor = palette.dangerContainer,
                            contentColor = if (palette.isDark) Color(0xFFFFB4AE) else palette.dangerAccent,
                        )
                    }
                }
                if (inspection.machineId.isNullOrBlank()) {
                    Text(
                        text = stringResource(R.string.spacepro_gov_skill_unattested_host),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
                // R21-P1-4: Disclose explicitly that scope=shared inspection reads from the assistant's current computer.
                Text(
                    text = stringResource(R.string.spacepro_gov_skill_shared_scope_note),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
                if (inspection.files.size > 1) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        inspection.files.forEach { fileEntry ->
                            val isActive = fileEntry.path == inspection.activeFile
                            GovernanceActionPill(
                                label = SpatialAssistantGovernanceModel.sanitizeExactTarget(fileEntry.path)
                                    ?: fileEntry.path,
                                onClick = { if (!isActive) onSelectFile(fileEntry.path) },
                                enabled = !controlsBusy,
                                tone = if (isActive) GovernancePillTone.Primary else GovernancePillTone.Neutral,
                                isSelected = isActive,
                                compact = true,
                                singleLine = false,
                            )
                        }
                    }
                }
                val safeStatus = SpatialAssistantGovernanceModel.sanitizeDetail(inspection.statusText)
                if (inspection.status != "ready" && safeStatus != null) {
                    Text(
                        text = safeStatus,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                } else {
                    Text(
                        text = safeBody.ifBlank { stringResource(R.string.spacepro_gov_skill_detail_empty) },
                        style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = if (contentExpanded) Int.MAX_VALUE else 24,
                        overflow = TextOverflow.Ellipsis,
                        onTextLayout = { layoutResult ->
                            if (!contentExpanded) {
                                hasVisualOverflow = layoutResult.hasVisualOverflow
                            }
                        },
                    )
                    if (canExpand || contentExpanded) {
                        GovernanceActionPill(
                            label = stringResource(
                                if (contentExpanded) R.string.spacepro_gov_show_less else R.string.spacepro_gov_show_more,
                            ),
                            onClick = { contentExpanded = !contentExpanded },
                            tone = GovernancePillTone.Neutral,
                            compact = true,
                        )
                    }
                }
            }
            else -> Text(
                text = SpatialAssistantGovernanceModel.sanitizeExactTarget(skillName) ?: "",
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}

@Composable
private fun localizedInfoCategoryLabel(cat: String): String = when (cat) {
    "health" -> stringResource(R.string.spacepro_gov_cat_health)
    "finance" -> stringResource(R.string.spacepro_gov_cat_finance)
    "relationships" -> stringResource(R.string.spacepro_gov_cat_relationships)
    "emotion" -> stringResource(R.string.spacepro_gov_cat_emotion)
    "legal_id" -> stringResource(R.string.spacepro_gov_cat_legal_id)
    else -> SpatialAssistantGovernanceModel.sanitizeDetail(cat) ?: ""
}
