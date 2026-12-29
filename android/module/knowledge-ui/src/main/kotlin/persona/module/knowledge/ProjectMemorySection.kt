package persona.module.knowledge

import androidx.annotation.StringRes
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.api.ProjectMemoryKind
import persona.core.contracts.api.ProjectMemoryRecord
import persona.core.contracts.parseTime
import persona.core.designsystem.*

internal fun LazyListScope.projectMemorySection(
    state: ProjectMemoryState,
    showAll: Boolean,
    onToggleAll: () -> Unit,
    onRetry: () -> Unit,
    onQueryChange: (String) -> Unit,
    onTypeFilterChange: (ProjectMemoryTypeFilter) -> Unit,
    onClearFilters: () -> Unit,
    onOpenRecord: (ProjectMemoryRecord) -> Unit,
    onOpenRetire: (ProjectMemoryRecord) -> Unit,
    onDismissNotice: () -> Unit,
) {
    if (!state.sectionVisible) return

    item("project-memory-header", contentType = "section") {
        JSectionHeader(
            stringResource(R.string.knowledge_ui_memory_title),
            count = state.records.size.takeIf { state.phase == ProjectMemoryPhase.Ready && it > 0 },
        )
    }

    state.notice?.let { notice ->
        item("project-memory-notice", contentType = "notice") {
            JNotice(
                notice.text(),
                modifier = Modifier
                    .padding(bottom = Tokens.Space.xs)
                    .clickable(onClick = onDismissNotice)
                    .testTag("knowledge-memory-notice"),
            )
        }
    }

    if (state.phase == ProjectMemoryPhase.Error) {
        val err = state.loadError
        item("project-memory-error", contentType = "notice") {
            JNotice(
                stringResource(R.string.knowledge_ui_memory_load_failed, err?.text().orEmpty()),
                modifier = Modifier
                    .padding(bottom = Tokens.Space.xs)
                    .testTag("knowledge-memory-load-error"),
                status = Status.NeedsYou,
                actionLabel = stringResource(R.string.knowledge_ui_retry),
                onAction = onRetry,
            )
        }
        return
    }

    state.refreshError?.let { err ->
        item("project-memory-refresh-error", contentType = "notice") {
            JNotice(
                stringResource(R.string.knowledge_ui_memory_load_failed, err.text()),
                modifier = Modifier
                    .padding(bottom = Tokens.Space.xs)
                    .testTag("knowledge-memory-refresh-error"),
                status = Status.NeedsYou,
                actionLabel = stringResource(R.string.knowledge_ui_retry),
                onAction = onRetry,
            )
        }
    }

    val records = state.records
    if (records.isEmpty()) {
        if (state.retiring != null) {
            item("project-memory-empty", contentType = "note") {
                JGroupItem(GroupPosition.Single) {
                    Text(
                        stringResource(R.string.knowledge_ui_memory_empty),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink3,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(horizontal = rowPadding, vertical = Tokens.Space.m)
                            .testTag("knowledge-memory-empty"),
                    )
                }
            }
        }
    } else {
        item("project-memory-controls", contentType = "controls") {
            ProjectMemoryControls(
                state = state,
                onQueryChange = onQueryChange,
                onTypeFilterChange = onTypeFilterChange,
            )
        }
        val visible = state.filteredRecords
        if (visible.isEmpty()) {
            item("project-memory-no-results", contentType = "note") {
                JGroupItem(GroupPosition.Single) {
                    Column(
                        Modifier
                            .fillMaxWidth()
                            .padding(horizontal = rowPadding, vertical = Tokens.Space.m)
                            .testTag("knowledge-memory-no-results"),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        Text(
                            stringResource(R.string.knowledge_ui_memory_no_results_title),
                            style = PersonaTheme.type.body,
                            color = PersonaTheme.palette.ink,
                        )
                        Text(
                            stringResource(R.string.knowledge_ui_memory_no_results_body),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink2,
                        )
                        JButton(
                            stringResource(R.string.knowledge_ui_memory_clear_filters),
                            onClearFilters,
                            modifier = Modifier.testTag("knowledge-memory-clear-filters"),
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                        )
                    }
                }
            }
        } else {
            val more = visible.size > MEMORY_SHOWN
            val shown = if (showAll) visible else visible.take(MEMORY_SHOWN)
            val count = shown.size + if (more) 1 else 0
            itemsIndexed(
                shown,
                key = { _, record -> "memory/${record.id}" },
                contentType = { _, _ -> "memory" },
            ) { index, record ->
                JGroupItem(GroupPosition.of(index, count)) {
                    ProjectMemoryRow(
                        record = record,
                        onOpen = { onOpenRecord(record) },
                        onRetire = { onOpenRetire(record) },
                    )
                }
            }
            if (more) {
                item("project-memory-more", contentType = "row") {
                    JGroupItem(GroupPosition(first = false, last = true)) {
                        JRow(
                            if (showAll) stringResource(R.string.knowledge_ui_collapse)
                            else pluralStringResource(R.plurals.knowledge_ui_memory_show_all, visible.size, visible.size),
                            modifier = Modifier.testTag("knowledge-memory-more"),
                            onClick = onToggleAll,
                            chevron = false,
                        )
                    }
                }
            }
        }
    }

    if (records.isNotEmpty() || state.retiring != null) {
        item("project-memory-footer", contentType = "note") {
            Note(stringResource(R.string.knowledge_ui_memory_footer))
        }
    }
}

@Composable
private fun ProjectMemoryControls(
    state: ProjectMemoryState,
    onQueryChange: (String) -> Unit,
    onTypeFilterChange: (ProjectMemoryTypeFilter) -> Unit,
) {
    val searchLabel = stringResource(R.string.knowledge_ui_memory_search_label)
    val filterLabel = stringResource(R.string.knowledge_ui_memory_filter_label)
    Column(
        Modifier
            .fillMaxWidth()
            .padding(horizontal = rowPadding, vertical = Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSearchField(
            query = state.query,
            onQueryChange = onQueryChange,
            placeholder = stringResource(R.string.knowledge_ui_memory_search_placeholder),
            modifier = Modifier
                .fillMaxWidth()
                .semantics { contentDescription = searchLabel }
                .testTag("knowledge-memory-search"),
        )
        FlowRow(
            Modifier
                .fillMaxWidth()
                .semantics { contentDescription = filterLabel },
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            ProjectMemoryTypeFilter.entries.forEach { filter ->
                JChip(
                    text = stringResource(filter.labelRes()),
                    modifier = Modifier.testTag("knowledge-memory-filter-${filter.wire}"),
                    selected = state.typeFilter == filter,
                    onClick = { onTypeFilterChange(filter) },
                    count = state.typeCount(filter),
                )
            }
        }
        Text(
            stringResource(
                R.string.knowledge_ui_memory_showing_count,
                state.filteredRecords.size,
                state.records.size,
            ),
            style = PersonaTheme.type.micro,
            color = PersonaTheme.palette.ink3,
            modifier = Modifier.testTag("knowledge-memory-count"),
        )
    }
}

@Composable
private fun ProjectMemoryRow(
    record: ProjectMemoryRecord,
    onOpen: () -> Unit,
    onRetire: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val recorded = formatMemoryTimestamp(record.recordedAt)
    val summary = record.summary?.takeIf { it.isNotBlank() && it != record.text }
    val source = record.source?.takeIf { it.isNotBlank() }
    Column(
        Modifier
            .fillMaxWidth()
            .clickable(role = Role.Button, onClick = onOpen)
            .padding(horizontal = rowPadding, vertical = Tokens.Space.m)
            .testTag("knowledge-memory-${record.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JTag(
                text = stringResource(record.type.labelRes()),
                status = if (record.type == ProjectMemoryKind.Pitfall) Status.NeedsYou else null,
            )
            if (recorded != null) {
                Text(
                    recorded,
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        if (record.text.isNotBlank()) {
            Text(record.text, style = PersonaTheme.type.body, color = palette.ink)
        }
        if (summary != null) {
            Text(summary, style = PersonaTheme.type.callout, color = palette.ink2)
        }
        if (source != null) {
            Text(
                stringResource(R.string.knowledge_ui_memory_source, source),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
            )
        }
        Row(
            Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.End,
        ) {
            JButton(
                stringResource(R.string.knowledge_ui_memory_retire),
                onRetire,
                modifier = Modifier.testTag("knowledge-memory-retire-${record.id}"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
            )
        }
    }
}

/** Full text of one memory record with its metadata and the retire action, opened from a list row. */
@Composable
internal fun ProjectMemoryReaderSheet(
    record: ProjectMemoryRecord,
    onRetire: () -> Unit,
    onDismiss: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val recorded = formatMemoryTimestamp(record.recordedAt)
    val summary = record.summary?.takeIf { it.isNotBlank() && it != record.text }
    val source = record.source?.takeIf { it.isNotBlank() }
    JSheet(
        onDismiss = onDismiss,
        title = stringResource(R.string.knowledge_ui_memory_reader_title),
        scrollable = true,
    ) {
        Column(
            Modifier
                .fillMaxWidth()
                .testTag("knowledge-memory-reader"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            FlowRow(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JTag(
                    text = stringResource(record.type.labelRes()),
                    status = if (record.type == ProjectMemoryKind.Pitfall) Status.NeedsYou else null,
                )
                Text(
                    stringResource(R.string.knowledge_ui_memory_reader_source),
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                )
            }
            if (recorded != null) {
                Text(recorded, style = PersonaTheme.type.micro, color = palette.ink3)
            }
            if (source != null) {
                Text(
                    stringResource(R.string.knowledge_ui_memory_source, source),
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                )
            }
            if (record.text.isNotBlank()) {
                SelectionContainer {
                    Text(
                        record.text,
                        style = PersonaTheme.type.body,
                        color = palette.ink,
                        modifier = Modifier.testTag("knowledge-memory-reader-text"),
                    )
                }
            }
            if (summary != null) {
                Text(summary, style = PersonaTheme.type.callout, color = palette.ink2)
            }
            Text(
                stringResource(R.string.knowledge_ui_memory_reader_note),
                style = PersonaTheme.type.callout,
                color = palette.ink2,
            )
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
            ) {
                JButton(
                    stringResource(R.string.knowledge_ui_memory_reader_back),
                    onDismiss,
                    modifier = Modifier.testTag("knowledge-memory-reader-back"),
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Small,
                )
                JButton(
                    stringResource(R.string.knowledge_ui_memory_retire),
                    onRetire,
                    modifier = Modifier.testTag("knowledge-memory-reader-retire"),
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Small,
                )
            }
        }
    }
}

@Composable
internal fun RetireProjectMemoryDialog(
    state: ProjectMemoryState,
    onReasonChange: (String) -> Unit,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    val record = state.retiring ?: return
    val palette = PersonaTheme.palette
    val recorded = formatMemoryTimestamp(record.recordedAt)
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.knowledge_ui_memory_retire_title),
        confirm = stringResource(R.string.knowledge_ui_memory_retire) to onConfirm,
        dismiss = stringResource(R.string.knowledge_ui_cancel) to onDismiss,
        destructive = true,
        confirmEnabled = state.canConfirmRetire,
        confirmLoading = state.retireBusy,
        dismissEnabled = !state.retireBusy,
    ) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .testTag("knowledge-memory-retire-dialog"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JGroupItem(GroupPosition.Single) {
                Column(
                    Modifier
                        .fillMaxWidth()
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    ) {
                        JTag(
                            text = stringResource(record.type.labelRes()),
                            status = if (record.type == ProjectMemoryKind.Pitfall) Status.NeedsYou else null,
                        )
                        if (recorded != null) {
                            Text(
                                recorded,
                                style = PersonaTheme.type.micro,
                                color = palette.ink3,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                    if (record.text.isNotBlank()) {
                        Text(record.text, style = PersonaTheme.type.body, color = palette.ink)
                    }
                }
            }
            Text(
                stringResource(R.string.knowledge_ui_memory_retire_body),
                style = PersonaTheme.type.callout,
                color = palette.ink2,
            )
            JTextField(
                value = state.retireReason,
                onValueChange = onReasonChange,
                modifier = Modifier.testTag("knowledge-memory-retire-reason"),
                label = stringResource(R.string.knowledge_ui_memory_reason_label),
                placeholder = stringResource(R.string.knowledge_ui_memory_reason_placeholder),
                singleLine = false,
                minLines = 2,
                maxLines = 4,
                enabled = !state.retireBusy,
                isError = state.reasonOverLimit,
                supportingText = stringResource(
                    if (state.reasonOverLimit) R.string.knowledge_ui_memory_reason_too_long
                    else R.string.knowledge_ui_memory_reason_hint,
                    MEMORY_REASON_MAX,
                ),
            )
            state.retireError?.let { err ->
                JNotice(
                    err.text(),
                    modifier = Modifier.testTag("knowledge-memory-retire-error"),
                    status = Status.NeedsYou,
                )
            }
        }
    }
}

@Composable
private fun formatMemoryTimestamp(raw: String?): String? {
    val locale = currentLocale
    return remember(raw, locale) {
        val instant = parseTime(raw) ?: return@remember null
        LocalizedFormats.format(instant, LocalizedFormats.MONTH_DAY_TIME, locale)
    }
}

@StringRes
private fun ProjectMemoryKind.labelRes(): Int = when (this) {
    ProjectMemoryKind.Outcome -> R.string.knowledge_ui_memory_kind_outcome
    ProjectMemoryKind.Decision -> R.string.knowledge_ui_memory_kind_decision
    ProjectMemoryKind.Pitfall -> R.string.knowledge_ui_memory_kind_pitfall
    ProjectMemoryKind.Unknown -> R.string.knowledge_ui_memory_kind_other
}

@StringRes
private fun ProjectMemoryTypeFilter.labelRes(): Int = when (this) {
    ProjectMemoryTypeFilter.All -> R.string.knowledge_ui_all
    ProjectMemoryTypeFilter.Decision -> R.string.knowledge_ui_memory_kind_decision
    ProjectMemoryTypeFilter.Outcome -> R.string.knowledge_ui_memory_kind_outcome
    ProjectMemoryTypeFilter.Pitfall -> R.string.knowledge_ui_memory_kind_pitfall
}
