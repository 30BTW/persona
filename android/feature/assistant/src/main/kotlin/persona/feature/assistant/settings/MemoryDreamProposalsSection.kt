package persona.feature.assistant.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.LinkAnnotation
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.withLink
import persona.core.contracts.api.MemoryDreamBoundaryPattern
import persona.core.contracts.api.MemoryDreamProposal
import persona.core.contracts.api.MemoryDreamProposalScope
import persona.core.contracts.api.MemoryDreamProposalStatus
import persona.core.contracts.api.MemoryDreamRegressionGateStatus
import persona.core.contracts.api.MemoryDreamRegressionSummary
import persona.core.contracts.generated.MemoryDreamSourceKind
import persona.core.designsystem.CardLinks
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JTag
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.navigation.HubPage
import persona.feature.assistant.R

/** A source link that is safe to open from a proposal card. */
internal sealed interface MemoryDreamSourceLink {
    /** An http or https web address opened by the system browser. */
    data class External(val url: String) : MemoryDreamSourceLink

    /** A hub conversation deep link opened inside the app. */
    data class Conversation(val page: HubPage.Conversation) : MemoryDreamSourceLink
}

/**
 * Accepts only safe source links: http / https web addresses (validated by [CardLinks.webUrl]) and hub
 * `/persona/...` conversation deep links. Other schemes (`javascript:`, `data:`, `file:`, `intent:`, ...),
 * protocol-relative URLs and control characters are rejected.
 */
internal fun memoryDreamSafeSourceLink(href: String): MemoryDreamSourceLink? {
    val trimmed = href.trim()
    if (trimmed.isEmpty() || trimmed.any { it.isISOControl() || it.isWhitespace() }) return null
    CardLinks.webUrl(trimmed)?.let { return MemoryDreamSourceLink.External(it) }
    memoryDreamConversation(trimmed)?.let { return MemoryDreamSourceLink.Conversation(it) }
    return null
}

@Composable
internal fun MemoryDreamProposalsSection(
    state: MemoryDreamFeedbackState,
    policy: MemoryDreamProposalPolicy = MemoryDreamProposalPolicy(),
    onApprove: (MemoryDreamProposal) -> Unit,
    onCancel: (MemoryDreamProposal) -> Unit,
    onOpenSource: (HubPage.Conversation) -> Unit,
) {
    if (!state.showsProposals) return
    val palette = PersonaTheme.palette
    val confirmation = remember(policy) { MemoryDreamConfirmationGate(policy) }
    var confirmationRevision by remember { mutableStateOf(0) }
    val pendingConfirm = remember(
        state.proposals,
        state.proposalsRevision,
        state.proposalsSupported,
        policy.scopeGeneration,
        confirmationRevision,
    ) { confirmation.current(state) }
    Column(
        Modifier.fillMaxWidth().padding(top = Tokens.Space.s)
            .testTag("memory-dream-proposals")
            .semantics { liveRegion = LiveRegionMode.Polite },
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                stringResource(R.string.assistant_memory_dream_proposals_title),
                modifier = Modifier.weight(1f).testTag("memory-dream-proposals-title"),
                style = PersonaTheme.type.title,
                color = palette.ink,
            )
            if (state.proposals.isNotEmpty()) {
                JTag(state.proposals.size.toString(), modifier = Modifier.testTag("memory-dream-proposals-count"))
            }
        }
        state.proposals.forEach { proposal ->
            ProposalCard(
                proposal = proposal,
                error = state.proposalErrors[proposal.id.raw],
                state = state,
                policy = policy,
                onApprove = {
                    if (policy.requiresConfirmation(proposal)) {
                        confirmation.open(state, proposal)
                        confirmationRevision++
                    } else {
                        onApprove(proposal)
                    }
                },
                onCancel = { onCancel(proposal) },
                onOpenSource = onOpenSource,
            )
        }
        if (state.regressionCount > 0) {
            Text(
                stringResource(R.string.assistant_memory_dream_regression_note, state.regressionCount),
                modifier = Modifier.padding(horizontal = Tokens.Space.xs).testTag("memory-dream-regression-note"),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }
    }
    pendingConfirm?.let {
        JDialog(
            onDismiss = {
                confirmation.clear()
                confirmationRevision++
            },
            title = stringResource(R.string.assistant_memory_dream_global_confirm_title),
            text = stringResource(R.string.assistant_memory_dream_global_confirm_text),
            confirm = stringResource(R.string.assistant_memory_dream_global_confirm_action) to {
                val target = confirmation.confirm(state)
                confirmationRevision++
                if (target != null) onApprove(target)
            },
            dismiss = stringResource(R.string.assistant_memory_dream_cancel) to {
                confirmation.clear()
                confirmationRevision++
            },
        )
    }
}

@Composable
private fun ProposalCard(
    proposal: MemoryDreamProposal,
    error: MemoryDreamProposalError?,
    state: MemoryDreamFeedbackState,
    policy: MemoryDreamProposalPolicy,
    onApprove: () -> Unit,
    onCancel: () -> Unit,
    onOpenSource: (HubPage.Conversation) -> Unit,
) {
    val palette = PersonaTheme.palette
    val isGlobal = proposal.scope == MemoryDreamProposalScope.GlobalBoundary
    val pattern = if (isGlobal) proposal.boundaryPattern else null
    val title = when {
        isGlobal -> stringResource(memoryDreamBoundaryTitle(pattern))
        proposal.entityLabel.isNotBlank() -> proposal.entityLabel
        proposal.summary.isNotBlank() -> proposal.summary
        else -> stringResource(R.string.assistant_memory_dream_scope_unknown)
    }
    val pairs = proposal.pairs
    val regression = proposal.regression
    val deciding = proposal.id.raw in state.decidingIds
    val approving = proposal.id.raw in state.approvingIds
    val rejecting = deciding && !approving
    val pending = proposal.status == MemoryDreamProposalStatus.Pending
    val gateReady = policy.approvalAllowed(proposal)
    val sources = proposal.sources.orEmpty().mapNotNull { source ->
        memoryDreamSafeSourceLink(source.href)?.let { source to it }
    }
    JGroupItem(
        GroupPosition.Single,
        separate = true,
        modifier = Modifier.testTag("memory-dream-proposal-${proposal.id.raw}"),
    ) {
        Column(
            Modifier.fillMaxWidth().padding(Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                title,
                modifier = Modifier.testTag("memory-dream-proposal-title"),
                style = PersonaTheme.type.title,
                color = palette.ink,
            )
            JTag(
                memoryDreamScopeLabel(proposal.scope),
                tone = if (isGlobal) Tone.Caution else Tone.Neutral,
                modifier = Modifier.testTag("memory-dream-proposal-scope"),
            )
            error?.let {
                JNotice(
                    proposalErrorText(it),
                    Modifier.fillMaxWidth()
                        .testTag("memory-dream-proposal-error-${proposal.id.raw}-${it.name.lowercase()}"),
                    status = Status.Error,
                )
            }
            val entitySummary = if (!isGlobal) {
                if (pairs.isNotEmpty()) {
                    stringResource(R.string.assistant_memory_dream_proposal_summary_entity, pairs.size, proposal.entityLabel)
                } else {
                    proposal.summary
                }
            } else {
                null
            }
            entitySummary?.takeIf(String::isNotBlank)?.let { summary ->
                Text(
                    summary,
                    modifier = Modifier.fillMaxWidth().testTag("memory-dream-proposal-summary"),
                    style = PersonaTheme.type.callout,
                    color = palette.ink2,
                )
            }
            if (isGlobal) {
                val guidance = when (pattern) {
                    MemoryDreamBoundaryPattern.UnpromptedCommitment,
                    MemoryDreamBoundaryPattern.PiggybackedAsk,
                    MemoryDreamBoundaryPattern.OversteppedAction,
                    -> stringResource(memoryDreamBoundaryGuidance(pattern))
                    else -> proposal.after
                }
                if (guidance.isNotBlank()) {
                    Text(
                        guidance,
                        modifier = Modifier.fillMaxWidth()
                            .clip(RoundedCornerShape(Tokens.Radius.control))
                            .background(palette.sunken)
                            .padding(Tokens.Space.sm)
                            .testTag("memory-dream-proposal-guidance"),
                        style = PersonaTheme.type.body,
                        color = palette.ink,
                    )
                }
            }
            val before = proposal.before?.takeIf { !isGlobal && it.isNotBlank() }
            if (before != null) {
                Column(
                    Modifier.fillMaxWidth()
                        .clip(RoundedCornerShape(Tokens.Radius.control))
                        .background(palette.sunken)
                        .padding(Tokens.Space.sm)
                        .testTag("memory-dream-proposal-replace-diff"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    Text(
                        stringResource(R.string.assistant_memory_dream_before),
                        style = PersonaTheme.type.caption,
                        color = palette.ink3,
                    )
                    Text(
                        before,
                        modifier = Modifier.fillMaxWidth().testTag("memory-dream-proposal-before"),
                        style = PersonaTheme.type.callout,
                        color = palette.ink2,
                    )
                    Text(
                        stringResource(R.string.assistant_memory_dream_after),
                        style = PersonaTheme.type.caption,
                        color = palette.ink3,
                    )
                    Text(
                        proposal.after,
                        modifier = Modifier.fillMaxWidth().testTag("memory-dream-proposal-after"),
                        style = PersonaTheme.type.callout,
                        color = palette.ink,
                    )
                }
            }
            if (pairs.isNotEmpty()) {
                Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    pairs.forEachIndexed { index, pair ->
                        Column(
                            Modifier.fillMaxWidth().testTag("memory-dream-proposal-pair-$index"),
                            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                        ) {
                            Text(
                                pair.before,
                                modifier = Modifier.fillMaxWidth()
                                    .clip(RoundedCornerShape(Tokens.Radius.control))
                                    .background(palette.diffDelFill)
                                    .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
                                style = PersonaTheme.type.callout,
                                color = palette.ink2,
                            )
                            Text(
                                pair.after,
                                modifier = Modifier.fillMaxWidth()
                                    .clip(RoundedCornerShape(Tokens.Radius.control))
                                    .background(palette.diffAddFill)
                                    .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
                                style = PersonaTheme.type.callout,
                                color = palette.ink,
                            )
                        }
                    }
                }
            }
            if (sources.isNotEmpty()) {
                val linkStyles = TextLinkStyles(
                    style = SpanStyle(color = palette.link, fontWeight = FontWeight.Medium, textDecoration = TextDecoration.Underline),
                )
                Column(
                    Modifier.fillMaxWidth().testTag("memory-dream-proposal-sources"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                ) {
                    Text(
                        stringResource(R.string.assistant_memory_dream_sources_count, sources.size),
                        style = PersonaTheme.type.caption,
                        color = palette.ink3,
                    )
                    sources.forEachIndexed { visibleIndex, (source, link) ->
                        val label = source.label?.takeIf(String::isNotBlank) ?: when (link) {
                            is MemoryDreamSourceLink.External -> CardLinks.shortLinkLabel(link.url)
                            is MemoryDreamSourceLink.Conversation -> stringResource(
                                if (source.kind == MemoryDreamSourceKind.Message) {
                                    R.string.assistant_memory_dream_source_message
                                } else {
                                    R.string.assistant_memory_dream_source_conversation
                                },
                                visibleIndex + 1,
                            )
                        }
                        val annotated = buildAnnotatedString {
                            when (link) {
                                is MemoryDreamSourceLink.External -> withLink(LinkAnnotation.Url(link.url, linkStyles)) {
                                    append(label)
                                }
                                is MemoryDreamSourceLink.Conversation -> withLink(
                                    LinkAnnotation.Clickable("memory-dream-source-$visibleIndex") { onOpenSource(link.page) },
                                ) { append(label) }
                            }
                        }
                        Text(
                            annotated,
                            modifier = Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xxs)
                                .testTag("memory-dream-proposal-source-$visibleIndex"),
                            style = PersonaTheme.type.callout,
                            color = palette.link,
                            textDecoration = TextDecoration.Underline,
                        )
                    }
                }
            }
            if (regression != null) {
                RegressionGate(regression)
            }
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                JButton(
                    text = stringResource(R.string.assistant_memory_dream_reject),
                    onClick = onCancel,
                    modifier = Modifier.weight(1f).testTag("memory-dream-proposal-reject-${proposal.id.raw}"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Medium,
                    enabled = !deciding && pending,
                    loading = rejecting,
                    loadingText = stringResource(R.string.assistant_memory_dream_working),
                )
                JButton(
                    text = stringResource(R.string.assistant_memory_dream_approve),
                    onClick = onApprove,
                    modifier = Modifier.weight(1f).testTag("memory-dream-proposal-approve-${proposal.id.raw}"),
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = !deciding && pending && gateReady,
                    loading = approving,
                    loadingText = stringResource(R.string.assistant_memory_dream_working),
                )
            }
        }
    }
}

@Composable
private fun RegressionGate(regression: MemoryDreamRegressionSummary) {
    val palette = PersonaTheme.palette
    val status = regression.status
    val badge = when (status) {
        MemoryDreamRegressionGateStatus.Ready -> R.string.assistant_memory_dream_gate_ready_badge
        MemoryDreamRegressionGateStatus.Failed -> R.string.assistant_memory_dream_gate_failed_badge
        MemoryDreamRegressionGateStatus.Missing -> R.string.assistant_memory_dream_gate_missing_badge
        MemoryDreamRegressionGateStatus.Stale -> R.string.assistant_memory_dream_gate_stale_badge
        MemoryDreamRegressionGateStatus.Unverified -> R.string.assistant_memory_dream_gate_unverified_badge
        is MemoryDreamRegressionGateStatus.Unknown -> R.string.assistant_memory_dream_gate_unknown_badge
    }
    val tone = when (status) {
        MemoryDreamRegressionGateStatus.Ready -> Tone.Positive
        MemoryDreamRegressionGateStatus.Failed -> Tone.Danger
        else -> Tone.Caution
    }
    val detail = when (status) {
        MemoryDreamRegressionGateStatus.Ready -> stringResource(
            R.string.assistant_memory_dream_gate_ready_detail,
            regression.pass,
            regression.executable,
        )
        MemoryDreamRegressionGateStatus.Failed -> if (regression.hardBlock > 0) {
            stringResource(
                R.string.assistant_memory_dream_gate_failed_hard_block_detail,
                regression.fail,
                regression.hardBlock,
                regression.pass,
                regression.executable,
            )
        } else {
            stringResource(
                R.string.assistant_memory_dream_gate_failed_detail,
                regression.fail,
                regression.executable,
                regression.pass,
            )
        }
        MemoryDreamRegressionGateStatus.Missing -> stringResource(
            R.string.assistant_memory_dream_gate_missing_detail,
            regression.requiredExecutable,
        )
        MemoryDreamRegressionGateStatus.Stale -> stringResource(
            R.string.assistant_memory_dream_gate_stale_detail,
            regression.pass,
            regression.executable,
        )
        MemoryDreamRegressionGateStatus.Unverified -> stringResource(
            R.string.assistant_memory_dream_gate_unverified_detail,
            regression.executable,
            regression.requiredExecutable,
            regression.unverified,
        )
        is MemoryDreamRegressionGateStatus.Unknown -> stringResource(R.string.assistant_memory_dream_gate_unknown_detail)
    }
    val hasCounts = regression.executable > 0 || regression.fail > 0 || regression.hardBlock > 0 || regression.unverified > 0
    Column(
        Modifier.fillMaxWidth()
            .clip(RoundedCornerShape(Tokens.Radius.control))
            .background(palette.sunken)
            .padding(Tokens.Space.sm)
            .testTag("memory-dream-proposal-regression"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        JTag(stringResource(badge), tone = tone, modifier = Modifier.testTag("memory-dream-proposal-gate-badge"))
        Text(
            detail,
            modifier = Modifier.fillMaxWidth().testTag("memory-dream-proposal-gate-detail"),
            style = PersonaTheme.type.callout,
            color = if (status == MemoryDreamRegressionGateStatus.Failed) palette.danger.text else palette.ink2,
        )
        if (hasCounts) {
            Text(
                stringResource(
                    R.string.assistant_memory_dream_gate_metrics_summary,
                    regression.pass,
                    regression.fail,
                    regression.hardBlock,
                    regression.unverified,
                    regression.executable,
                    regression.requiredExecutable,
                ),
                modifier = Modifier.fillMaxWidth().testTag("memory-dream-proposal-gate-metrics"),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }
    }
}

@Composable
private fun proposalErrorText(error: MemoryDreamProposalError): String = stringResource(when (error) {
    MemoryDreamProposalError.GateConflict -> R.string.assistant_memory_dream_proposal_gate_conflict
    MemoryDreamProposalError.Conflict -> R.string.assistant_memory_dream_proposal_conflict
    MemoryDreamProposalError.Denied -> R.string.assistant_memory_dream_proposal_gate_denied
    MemoryDreamProposalError.Forbidden -> R.string.assistant_memory_dream_proposal_read_only
    MemoryDreamProposalError.Failed -> R.string.assistant_memory_dream_proposal_failed
})

@Composable
private fun memoryDreamScopeLabel(scope: MemoryDreamProposalScope): String = stringResource(when (scope) {
    MemoryDreamProposalScope.EntityStyle -> R.string.assistant_memory_dream_scope_entity_style
    MemoryDreamProposalScope.GlobalBoundary -> R.string.assistant_memory_dream_scope_global_boundary
    is MemoryDreamProposalScope.Unknown -> R.string.assistant_memory_dream_scope_unknown
})

private fun memoryDreamBoundaryTitle(pattern: MemoryDreamBoundaryPattern?): Int = when (pattern) {
    MemoryDreamBoundaryPattern.UnpromptedCommitment -> R.string.assistant_memory_dream_boundary_title_unprompted_commitment
    MemoryDreamBoundaryPattern.PiggybackedAsk -> R.string.assistant_memory_dream_boundary_title_piggybacked_ask
    MemoryDreamBoundaryPattern.OversteppedAction -> R.string.assistant_memory_dream_boundary_title_overstepped_action
    else -> R.string.assistant_memory_dream_boundary_title_unknown
}

private fun memoryDreamBoundaryGuidance(pattern: MemoryDreamBoundaryPattern?): Int = when (pattern) {
    MemoryDreamBoundaryPattern.UnpromptedCommitment -> R.string.assistant_memory_dream_boundary_guidance_unprompted_commitment
    MemoryDreamBoundaryPattern.PiggybackedAsk -> R.string.assistant_memory_dream_boundary_guidance_piggybacked_ask
    MemoryDreamBoundaryPattern.OversteppedAction -> R.string.assistant_memory_dream_boundary_guidance_overstepped_action
    else -> R.string.assistant_memory_dream_boundary_title_unknown
}
