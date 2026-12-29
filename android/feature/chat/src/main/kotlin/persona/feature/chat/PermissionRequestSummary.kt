package persona.feature.chat

import persona.core.designsystem.text
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.Interaction
import persona.core.contracts.SettingsApprovalDiff
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PersonaTypography
import persona.core.designsystem.Tokens
import persona.core.designsystem.cardLinkAnnotatedString
import persona.core.domain.answer.OutboundBodySource
import persona.core.domain.answer.OutboundPreviewFoldLines
import persona.core.domain.answer.outboundPreviewSummary
import persona.core.domain.answer.permissionSummary

/** Shared by the request inbox and the conversation authorization panel. */
@Composable
fun PermissionRequestSummary(request: Interaction, maxLines: Int = Int.MAX_VALUE, linkify: Boolean = true) {
    val diff = remember(request) { SettingsApprovalDiff.from(request) }
    if (diff != null) {
        SettingsApprovalDiffView(diff)
        return
    }
    val summary = remember(request) { request.permissionSummary() }
    val whole = request.showsWholeCardLinks
    val text = summary.text.text()
    val collapsedLines = if (summary.monospace) 2 else maxLines
    var expanded by remember(request.id, request.createdAt, text) { mutableStateOf(false) }
    var overflows by remember(text, collapsedLines) { mutableStateOf(false) }
    val toggleExpanded: () -> Unit = { expanded = !expanded }
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Text(
            if (summary.monospace || !linkify) AnnotatedString(text) else cardLinkAnnotatedString(text, whole = whole),
            style = PersonaTypography.cardBody,
            fontFamily = if (summary.monospace) FontFamily.Monospace else null,
            maxLines = if (expanded) Int.MAX_VALUE else collapsedLines,
            overflow = TextOverflow.Ellipsis,
            onTextLayout = { layout -> if (!expanded && layout.hasVisualOverflow) overflows = true },
            modifier = Modifier.testTag("permission-request-summary"),
        )
        if (overflows) {
            JTextButton(
                text = stringResource(
                    if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                    else persona.core.designsystem.R.string.designsystem_show_full_text,
                ),
                onClick = toggleExpanded,
                modifier = Modifier.testTag("permission-summary-expand"),
            )
        }
        summary.description?.let {
            Text(
                if (linkify) cardLinkAnnotatedString(it, whole = whole) else AnnotatedString(it),
                style = PersonaTypography.meta,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/**
 * Canonical outward message preview block (U1-V1/V3/V5/V6): target, mentions, sender, attachments, quoted reply,
 * the full body with explicit expand/collapse, and the truncation notice. The body is always `message_preview`
 * (or editable text through the separate editor), never the shortcut summary.
 */
@Composable
fun OutboundPreviewBlock(interaction: Interaction, modifier: Modifier = Modifier) {
    val preview = remember(interaction) { interaction.outboundPreviewSummary() }
    val hasPreview = interaction.messagePreview != null
    if (!hasPreview) return
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val body = preview.body.orEmpty()
    val showsBody = preview.bodySource != OutboundBodySource.Absent && body.isNotBlank()
    var expanded by remember(interaction.id, interaction.createdAt, body) { mutableStateOf(false) }
    var bodyOverflows by remember(body) { mutableStateOf(false) }
    val toggleExpanded: () -> Unit = { expanded = !expanded }
    Column(
        modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(Tokens.Radius.card))
            .background(palette.sunken)
            .padding(Tokens.Space.m)
            .testTag("outbound-preview"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        preview.targetText?.let { target ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-target"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_to), style = type.caption, color = palette.ink3)
                Text(target, Modifier.weight(1f), style = type.callout.copy(fontWeight = FontWeight.Medium), color = palette.ink)
            }
        }
        if (preview.mentions.isNotEmpty()) {
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-mentions"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_mentions), style = type.caption, color = palette.ink3)
                Text(
                    preview.mentions.joinToString(" ") { "@$it" },
                    Modifier.weight(1f), style = type.callout, color = palette.ink,
                )
            }
        }
        preview.senderLabel?.takeIf(String::isNotBlank)?.let { sender ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-sender"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_sender), style = type.caption, color = palette.ink3)
                Text(sender, Modifier.weight(1f), style = type.callout, color = palette.ink)
            }
        }
        if (preview.attachments.isNotEmpty()) {
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-attachments"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_attachments), style = type.caption, color = palette.ink3)
                Text(
                    preview.attachments.joinToString(", "),
                    Modifier.weight(1f), style = type.callout, color = palette.ink,
                )
            }
        }
        preview.replyPreview?.let { reply ->
            Row(
                Modifier.fillMaxWidth().semantics(mergeDescendants = true) {}.testTag("outbound-preview-reply"),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(stringResource(R.string.chat_outbound_preview_reply), style = type.caption, color = palette.ink3)
                Text(reply, Modifier.weight(1f), style = type.callout, color = palette.ink2)
            }
        }
        if (showsBody) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(stringResource(R.string.chat_outbound_preview_body), style = type.caption, color = palette.ink3)
                Text(
                    body,
                    style = type.body,
                    color = palette.ink,
                    maxLines = if (expanded) Int.MAX_VALUE else OutboundPreviewFoldLines,
                    overflow = TextOverflow.Ellipsis,
                    onTextLayout = { layout -> if (!expanded && layout.hasVisualOverflow) bodyOverflows = true },
                    modifier = Modifier.testTag("outbound-preview-body"),
                )
                if (bodyOverflows || body.lines().size > OutboundPreviewFoldLines || expanded) {
                    JTextButton(
                        text = stringResource(
                            if (expanded) persona.core.designsystem.R.string.designsystem_show_less
                            else persona.core.designsystem.R.string.designsystem_show_full_text,
                        ),
                        onClick = toggleExpanded,
                        modifier = Modifier.testTag("outbound-preview-expand"),
                    )
                }
            }
        }
        preview.truncationNotice?.let { notice ->
            Text(
                notice.text(),
                style = type.caption,
                color = palette.cautionText,
                modifier = Modifier.testTag("outbound-preview-truncation-notice"),
            )
        }
    }
}
