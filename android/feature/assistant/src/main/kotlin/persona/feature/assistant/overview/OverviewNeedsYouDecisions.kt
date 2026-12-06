package persona.feature.assistant.overview

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.Todo
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JStatusMark
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.domain.tasks.OverviewDecisionItem
import persona.feature.assistant.R
import persona.feature.assistant.NeedsYouGroupedRow
import persona.feature.assistant.NeedsYouLine

internal fun LazyListScope.overviewNeedsYouSection(
    decisions: List<OverviewDecisionItem>,
    lines: List<NeedsYouLine>,
    open: Boolean,
    onToggle: () -> Unit,
    actions: OverviewActions,
) {
    val total = decisions.size + lines.size
    if (total == 0) return
    item(key = "overview-header-needs-you") {
        JSectionHeader(
            title = stringResource(R.string.assistant_overview_section_needs_you),
            modifier = Modifier.testTag("overview-section-header-needs_you"),
            count = total,
            status = Status.NeedsYou,
            countTone = Status.NeedsYou,
            open = open,
            onClick = onToggle,
        ) {
            JTextButton(stringResource(R.string.assistant_overview_see_all), actions.onOpenTodos)
        }
    }
    if (!open) return
    decisions.forEach { decision ->
        item(key = "overview-decision-${decision.todo.id}") {
            OverviewDecisionCard(decision, actions.onOpenTodo, actions.onAnswerDecision)
        }
    }
    lines.forEachIndexed { index, line ->
        item(key = "overview-need-line-${line.key}") {
            NeedsYouGroupedRow(line, GroupPosition.of(index, lines.size), actions.onOpenNeedsYouLine)
        }
    }
}

/** Result of submitting a quick decision option from Overview. */
enum class OverviewDecisionAnswerResult { Taken, AlreadyHandled }

/** Callback executing `POST /api/v1/todos/{id}/accept` for an Overview quick decision. */
typealias OverviewDecisionSubmitter = (
    todo: Todo,
    optionLabel: String,
    onDone: (OverviewDecisionAnswerResult) -> Unit,
    onError: (String) -> Unit,
) -> Unit

/**
 * Renders one cross-direction pending to-do decision in Overview's Needs You section
 * (aligned with `web/src/views/OverviewNeedsYouDecisions.tsx`).
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun OverviewDecisionCard(
    decision: OverviewDecisionItem,
    onOpenTodo: (String) -> Unit,
    onSubmitOption: OverviewDecisionSubmitter?,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val feedback = LocalAppFeedback.current
    val failedTemplate = stringResource(R.string.assistant_overview_decision_failed)
    var submittingOption by remember(decision.todo.id, decision.askedAt) { mutableStateOf<String?>(null) }
    var answeredLabel by remember(decision.todo.id, decision.askedAt) { mutableStateOf<String?>(null) }
    var alreadyHandled by remember(decision.todo.id, decision.askedAt) { mutableStateOf(false) }

    val answered = answeredLabel != null || alreadyHandled
    val status = if (answered) Status.Idle else Status.NeedsYou

    JCard(
        modifier = modifier.testTag("overview-decision-${decision.todo.id}"),
        status = if (answered) null else Status.NeedsYou,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable(role = Role.Button) { onOpenTodo(decision.todo.id) },
                verticalAlignment = Alignment.Top,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JStatusMark(status = status, animated = !answered)
                Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        Text(
                            text = decision.todo.title,
                            modifier = Modifier.weight(1f, fill = false),
                            style = type.bodyStrong,
                            color = palette.ink,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                        decision.directionName?.let { direction ->
                            JTag(direction, Tone.Neutral)
                        }
                    }
                    if (decision.detail.isNotBlank()) {
                        Text(
                            text = decision.detail,
                            style = type.caption,
                            color = palette.ink2,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                if (!answered) {
                    Spacer(Modifier.width(Tokens.Space.xs))
                    JTag(stringResource(R.string.assistant_overview_decision_badge), status = Status.NeedsYou)
                }
            }

            if (answered) {
                val confirmation = if (alreadyHandled) {
                    stringResource(R.string.assistant_overview_decision_handled)
                } else {
                    stringResource(R.string.assistant_overview_decision_chosen, answeredLabel.orEmpty())
                }
                Text(confirmation, style = type.caption, color = palette.done.text)
            } else if (decision.canQuickPick && onSubmitOption != null) {
                val recommendedTag = stringResource(R.string.assistant_overview_decision_recommended)
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    decision.options.forEach { option ->
                        val isRecommended = decision.recommend != null && option.label == decision.recommend
                        val buttonText = if (isRecommended) "${option.label} · $recommendedTag" else option.label
                        JButton(
                            text = buttonText,
                            onClick = {
                                if (submittingOption != null) return@JButton
                                submittingOption = option.label
                                onSubmitOption(
                                    decision.todo,
                                    option.label,
                                    { result ->
                                        submittingOption = null
                                        if (result == OverviewDecisionAnswerResult.AlreadyHandled) {
                                            alreadyHandled = true
                                        } else {
                                            answeredLabel = option.label
                                        }
                                    },
                                    { message ->
                                        submittingOption = null
                                        feedback?.notice(
                                            String.format(failedTemplate, message),
                                            FeedbackStyle.Error,
                                        )
                                    },
                                )
                            },
                            modifier = Modifier.testTag("overview-decision-opt-${decision.todo.id}-${option.label}"),
                            kind = if (isRecommended) JButtonKind.Primary else JButtonKind.Secondary,
                            size = JButtonSize.Small,
                            loading = submittingOption == option.label,
                            enabled = submittingOption == null,
                        )
                    }
                    JButton(
                        text = stringResource(R.string.assistant_overview_decision_open),
                        onClick = { onOpenTodo(decision.todo.id) },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = submittingOption == null,
                    )
                }
            } else {
                JButton(
                    text = stringResource(R.string.assistant_overview_decision_review),
                    onClick = { onOpenTodo(decision.todo.id) },
                    modifier = Modifier.testTag("overview-decision-review-${decision.todo.id}"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                )
            }
        }
    }
}
