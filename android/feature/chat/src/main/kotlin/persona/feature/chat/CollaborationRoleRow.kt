package persona.feature.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.JSelectableText
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.rememberOpenEdge
import persona.core.designsystem.unfolding
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.CollaborationCalls
import persona.core.domain.lines.ModelChanges
import persona.core.domain.lines.SubagentStatus
import persona.core.domain.lines.Subagents

/** A collaboration's own disclosure sits beside supervision and the ordinary work summary. */
@Composable
internal fun CollaborationRoleRow(line: ChatLine.Collaboration, onToggle: (String) -> Unit) {
    val call = line.call
    val receipt = remember(call) { call.results.firstNotNullOfOrNull(CollaborationCalls::receipt) }
    val agents = LocalChatSubagents.current?.agents.orEmpty()
    val agent = call.use.item.toolUseId?.let(agents::get)
        ?: receipt?.let { found -> agents.values.firstOrNull { it.sessionId == found.sessionId } }
    val status = if (receipt != null && agent?.running == true && !call.failed) SubagentStatus.Running
        else Subagents.status(call, agent, line.live)
    val onlyReceipt = remember(call) {
        call.results.none { it.task?.terminal == true } && CollaborationCalls.receipt(Subagents.result(call)) != null
    }
    val role = if (line.role.isBlank()) stringResource(R.string.chat_collaboration_title)
        else stringResource(R.string.chat_source_label, line.role)
    val label = stringResource(
        if (status == SubagentStatus.Completed && onlyReceipt && agent == null)
            R.string.chat_collaboration_started
        else when (status) {
            SubagentStatus.Running -> R.string.chat_collaboration_running
            SubagentStatus.Completed -> R.string.chat_collaboration_done
            SubagentStatus.Failed -> R.string.chat_collaboration_failed
            SubagentStatus.Stopped -> R.string.chat_collaboration_stopped
        },
        role,
    )
    val edge = rememberOpenEdge(line.id).revealing(line.open)
    AssistantFoldLine(label, line.open, Modifier.heightIn(min = Tokens.MinTouch.android).testTag(line.id),
        onToggle = { onToggle(line.id) }, active = status == SubagentStatus.Running)
    if (line.open) {
        Column(Modifier.padding(start = Tokens.Space.l, bottom = Tokens.Space.s).unfolding(edge),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Subagents.prompt(call).takeIf(String::isNotBlank)?.let { CollaborationText(it) }
            val model = receipt?.model ?: agent?.model
            model?.takeIf(String::isNotBlank)?.let { CollaborationText(ModelChanges.replyModelName(it)) }
            val report = remember(call, agent) {
                Subagents.reports(call).lastOrNull { CollaborationCalls.receipt(it) == null }?.let { it.task?.detail ?: it.text }
                    ?: agent?.lastText
            }
            report?.takeIf(String::isNotBlank)?.let { CollaborationText(it, maxLines = 6, onMore = true) }
            var trace by remember(call.id) { mutableStateOf(false) }
            AssistantFoldLine(stringResource(R.string.chat_collaboration_trace), trace,
                Modifier.heightIn(min = Tokens.MinTouch.android), onToggle = { trace = !trace })
            if (trace) {
                ToolInputDetail(call.use.item, call.result?.item)
                call.results.firstOrNull { CollaborationCalls.receipt(it) != null }?.text?.let {
                    CollaborationText(it, maxLines = 6, onMore = true)
                }
            }
        }
    }
}

@Composable
private fun CollaborationText(text: String, maxLines: Int = Int.MAX_VALUE, onMore: Boolean = false) {
    var reading by remember { mutableStateOf(false) }
    JSelectableText(text, PersonaTheme.type.caption, PersonaTheme.palette.ink2, maxLines = maxLines)
    if (onMore) JTextButton(stringResource(R.string.chat_subagent_view_full), { reading = true })
    if (reading) FullTextReader(text, onDismiss = { reading = false }, plain = true)
}
