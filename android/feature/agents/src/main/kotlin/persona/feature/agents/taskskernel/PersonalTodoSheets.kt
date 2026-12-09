package persona.feature.agents.taskskernel

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import java.time.LocalDate
import java.util.UUID
import kotlinx.coroutines.launch
import persona.core.contracts.api.FieldUpdate
import persona.core.contracts.api.PersonalTodoCreate
import persona.core.contracts.api.PersonalTodoHandoffInput
import persona.core.contracts.api.PersonalTodoHandoffOffers
import persona.core.contracts.api.PersonalTodoHandoffReceipt
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.PersonalTodoPatch
import persona.core.contracts.api.PersonalTodoPlan
import persona.core.contracts.api.PersonalTodoPriority
import persona.core.contracts.api.PersonalTodoStep
import persona.core.contracts.api.PersonalTodoStepID
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JChip
import persona.core.designsystem.JDatePickerDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.agents.R

private val PriorityOrder = listOf(
    PersonalTodoPriority.Normal,
    PersonalTodoPriority.High,
    PersonalTodoPriority.Low,
)

/** Create or edit bottom sheet for Personal To-dos; supports civil due dates, priority, section, and checklist steps. */
@Composable
internal fun PersonalTodoEditorSheet(
    controller: PersonalTodosController,
    existing: PersonalTodoItem? = null,
    initialDueDate: LocalDate? = null,
    onDismiss: () -> Unit,
    onSaved: (PersonalTodoItem) -> Unit,
) {
    val scheduleOnly = existing?.scheduleOnly == true
    val hadDue = existing != null && (!existing.dueDate.isNullOrBlank() || !existing.dueAt.isNullOrBlank())
    var title by rememberSaveable(existing?.id?.raw) { mutableStateOf(existing?.title.orEmpty()) }
    var notes by rememberSaveable(existing?.id?.raw) { mutableStateOf(existing?.notes.orEmpty()) }
    var section by rememberSaveable(existing?.id?.raw) { mutableStateOf(existing?.section.orEmpty()) }
    var priority by remember(existing?.id?.raw) {
        mutableStateOf(
            if (existing?.priority in PriorityOrder) existing!!.priority else PersonalTodoPriority.Normal,
        )
    }
    var dueDateText by rememberSaveable(existing?.id?.raw, initialDueDate?.toString()) {
        mutableStateOf(existing?.dueDate ?: initialDueDate?.toString().orEmpty())
    }
    var dueCleared by remember(existing?.id?.raw) { mutableStateOf(false) }
    var datePickerOpen by remember { mutableStateOf(false) }
    val steps = remember(existing?.id?.raw) {
        mutableStateListOf<PersonalTodoStep>().apply { addAll(existing?.checklist.orEmpty()) }
    }
    var newStepTitle by rememberSaveable(existing?.id?.raw) { mutableStateOf("") }
    var saving by remember { mutableStateOf(false) }
    var errorText by remember { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(
            if (existing == null) R.string.agents_tasks_kernel_personal_new
            else R.string.agents_tasks_kernel_personal_edit,
        ),
        dismissible = !saving,
        scrollable = true,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            if (scheduleOnly) {
                JNotice(
                    text = stringResource(R.string.agents_tasks_kernel_schedule_only_notice),
                    status = Status.Idle,
                    icon = PersonaIcons.info,
                )
            }
            errorText?.let { JNotice(text = it, status = Status.NeedsYou, icon = PersonaIcons.error) }
            if (!scheduleOnly) {
                JTextField(
                    value = title,
                    onValueChange = { title = it },
                    label = stringResource(R.string.agents_tasks_kernel_field_title),
                    placeholder = stringResource(R.string.agents_tasks_kernel_personal_title_placeholder),
                    singleLine = true,
                    enabled = !saving,
                    modifier = Modifier.fillMaxWidth().testTag("personal-editor-title"),
                )
                JTextField(
                    value = notes,
                    onValueChange = { notes = it },
                    label = stringResource(R.string.agents_tasks_kernel_field_notes),
                    placeholder = stringResource(R.string.agents_tasks_kernel_field_notes_placeholder),
                    minLines = 2,
                    maxLines = 6,
                    enabled = !saving,
                    readingContent = true,
                    modifier = Modifier.fillMaxWidth().testTag("personal-editor-notes"),
                )
            }
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                Text(
                    text = stringResource(R.string.agents_tasks_kernel_priority_label),
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.ink2,
                )
                JSegmented(
                    options = PriorityOrder.map { p -> JSegment(stringResource(TasksKernelFormat.priorityLabelRes(p))) },
                    selected = PriorityOrder.indexOf(priority).coerceAtLeast(0),
                    onSelect = { idx -> priority = PriorityOrder[idx] },
                    compact = true,
                    modifier = Modifier.fillMaxWidth().testTag("personal-editor-priority"),
                )
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = if (dueDateText.isNotBlank()) {
                        stringResource(R.string.agents_tasks_kernel_due_on, dueDateText)
                    } else {
                        stringResource(R.string.agents_tasks_kernel_set_due_date)
                    },
                    onClick = { datePickerOpen = true },
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    icon = PersonaIcons.calendarView,
                    enabled = !saving,
                    modifier = Modifier.testTag("personal-editor-pick-due"),
                )
                if (dueDateText.isNotBlank() || (hadDue && !dueCleared)) {
                    JButton(
                        text = stringResource(R.string.agents_tasks_kernel_clear_due),
                        onClick = {
                            dueDateText = ""
                            dueCleared = true
                        },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = !saving,
                        modifier = Modifier.testTag("personal-editor-clear-due"),
                    )
                }
            }
            if (!scheduleOnly) {
                JTextField(
                    value = section,
                    onValueChange = { section = it },
                    label = stringResource(R.string.agents_tasks_kernel_section_label),
                    placeholder = stringResource(R.string.agents_tasks_kernel_section_placeholder),
                    singleLine = true,
                    enabled = !saving,
                    modifier = Modifier.fillMaxWidth().testTag("personal-editor-section"),
                )
                PersonalChecklistEditor(
                    steps = steps,
                    draft = newStepTitle,
                    onDraftChange = { newStepTitle = it },
                    onAddStep = {
                        val trimmed = newStepTitle.trim()
                        if (trimmed.isNotEmpty()) {
                            steps.add(PersonalTodoStep(PersonalTodoStepID("step-${UUID.randomUUID()}"), trimmed, false))
                            newStepTitle = ""
                        }
                    },
                    onRemoveStep = { idx -> if (idx in steps.indices) steps.removeAt(idx) },
                    enabled = !saving,
                )
            }
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.End),
            ) {
                JButton(
                    text = stringResource(persona.core.designsystem.R.string.designsystem_cancel),
                    onClick = onDismiss,
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = !saving,
                )
                JButton(
                    text = stringResource(
                        if (existing == null) R.string.agents_tasks_kernel_create
                        else R.string.agents_tasks_kernel_save_action,
                    ),
                    onClick = {
                        if ((!scheduleOnly && title.isBlank()) || saving) return@JButton
                        saving = true
                        errorText = null
                        val dueUpdate: FieldUpdate<String>? = when {
                            dueDateText.isNotBlank() -> FieldUpdate.Set(dueDateText)
                            dueCleared && hadDue -> FieldUpdate.Clear
                            else -> null
                        }
                        val dueAtClear: FieldUpdate<String>? =
                            if (dueCleared && !existing?.dueAt.isNullOrBlank()) FieldUpdate.Clear else null
                        val plan = PersonalTodoPlan(
                            dueAt = dueAtClear,
                            dueDate = dueUpdate,
                            priority = priority,
                            section = if (!scheduleOnly) section.trim().takeIf(String::isNotEmpty) else null,
                            checklist = if (!scheduleOnly) steps.toList() else null,
                        )
                        scope.launch {
                            val result = if (existing == null) {
                                controller.create(
                                    PersonalTodoCreate(
                                        title = title.trim(),
                                        notes = notes.takeIf(String::isNotBlank),
                                        plan = plan,
                                    ),
                                )
                            } else {
                                controller.patch(
                                    existing.id,
                                    PersonalTodoPatch(
                                        title = if (scheduleOnly) null else title.trim(),
                                        notes = if (scheduleOnly) null else notes,
                                        plan = plan,
                                    ),
                                )
                            }
                            saving = false
                            result.onSuccess(onSaved).onFailure { error ->
                                errorText = error.message?.takeIf(String::isNotBlank) ?: fallbackError
                            }
                        }
                    },
                    kind = JButtonKind.Primary,
                    size = JButtonSize.Medium,
                    enabled = (scheduleOnly || title.isNotBlank()) && !saving,
                    loading = saving,
                    modifier = Modifier.testTag("personal-editor-submit"),
                )
            }
        }
    }

    if (datePickerOpen) {
        val parsed = runCatching { LocalDate.parse(dueDateText) }.getOrNull()
        JDatePickerDialog(
            initial = parsed,
            onPick = { picked ->
                dueDateText = picked.toString()
                dueCleared = false
            },
            onDismiss = { datePickerOpen = false },
        )
    }
}

@Composable
private fun PersonalChecklistEditor(
    steps: List<PersonalTodoStep>,
    draft: String,
    onDraftChange: (String) -> Unit,
    onAddStep: () -> Unit,
    onRemoveStep: (Int) -> Unit,
    enabled: Boolean,
) {
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Text(
            text = stringResource(R.string.agents_tasks_kernel_checklist_title),
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2,
        )
        steps.forEachIndexed { index, step ->
            JGroupItem(GroupPosition.of(index, steps.size)) {
                JRow(
                    title = step.title,
                    trailing = {
                        JIconButton(
                            icon = PersonaIcons.close,
                            contentDescription = stringResource(R.string.agents_tasks_kernel_remove_step),
                            onClick = { onRemoveStep(index) },
                            enabled = enabled,
                        )
                    },
                )
            }
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JTextField(
                value = draft,
                onValueChange = onDraftChange,
                placeholder = stringResource(R.string.agents_tasks_kernel_add_step_placeholder),
                singleLine = true,
                enabled = enabled,
                modifier = Modifier.weight(1f).testTag("personal-editor-step-input"),
            )
            JButton(
                text = stringResource(R.string.agents_tasks_kernel_add_step_action),
                onClick = onAddStep,
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                enabled = enabled && draft.isNotBlank(),
                modifier = Modifier.testTag("personal-editor-step-add"),
            )
        }
    }
}

/** Bottom sheet for handing a personal to-do to the Assistant main chat, a conversation, or an active agent. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun PersonalTodoHandoffSheet(
    item: PersonalTodoItem,
    controller: PersonalTodosController,
    onDismiss: () -> Unit,
    onCompleted: (PersonalTodoHandoffReceipt) -> Unit,
) {
    var offers by remember { mutableStateOf<PersonalTodoHandoffOffers?>(null) }
    var loading by remember { mutableStateOf(true) }
    var loadError by remember { mutableStateOf<String?>(null) }
    var message by rememberSaveable(item.id.raw) { mutableStateOf("") }
    var clientId by rememberSaveable(item.id.raw) { mutableStateOf(UUID.randomUUID().toString()) }
    var submitting by remember { mutableStateOf(false) }
    var submitError by remember { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    val fallbackError = stringResource(R.string.agents_tasks_kernel_action_failed)

    LaunchedEffect(item.id, controller) {
        loading = true
        loadError = null
        controller.loadHandoffOffers(item.id).onSuccess { loaded ->
            offers = loaded
            if (message.isBlank() && loaded.presets.isNotEmpty()) {
                message = loaded.presets.first().ask
            }
            loading = false
        }.onFailure { error ->
            loadError = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            loading = false
        }
    }

    fun submit(input: PersonalTodoHandoffInput) {
        if (submitting) return
        submitting = true
        submitError = null
        scope.launch {
            val result = controller.handoff(item.id, input)
            submitting = false
            result.onSuccess(onCompleted).onFailure { error ->
                submitError = error.message?.takeIf(String::isNotBlank) ?: fallbackError
            }
        }
    }

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_tasks_kernel_handoff_title),
        dismissible = !submitting,
        scrollable = true,
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            submitError?.let { JNotice(text = it, status = Status.NeedsYou, icon = PersonaIcons.error) }
            when {
                loading -> JLoading(text = stringResource(R.string.agents_tasks_kernel_handoff_loading))
                loadError != null -> JNotice(text = loadError.orEmpty(), status = Status.NeedsYou, icon = PersonaIcons.error)
                offers != null -> {
                    val current = offers!!
                    if (current.main != null) {
                        Text(
                            text = stringResource(R.string.agents_tasks_kernel_handoff_main_title),
                            style = PersonaTheme.type.headline,
                            color = PersonaTheme.palette.ink,
                        )
                        if (current.presets.isNotEmpty()) {
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                            ) {
                                current.presets.forEach { preset ->
                                    JChip(
                                        text = preset.title,
                                        selected = message == preset.ask,
                                        onClick = { message = preset.ask },
                                    )
                                }
                            }
                        }
                        JTextField(
                            value = message,
                            onValueChange = { message = it },
                            label = stringResource(R.string.agents_tasks_kernel_handoff_prompt_label),
                            placeholder = stringResource(R.string.agents_tasks_kernel_handoff_prompt_placeholder),
                            minLines = 2,
                            maxLines = 5,
                            enabled = !submitting,
                            readingContent = true,
                            modifier = Modifier.fillMaxWidth().testTag("personal-handoff-message"),
                        )
                        JButton(
                            text = stringResource(R.string.agents_tasks_kernel_handoff_send_main),
                            onClick = { submit(PersonalTodoHandoffInput.SendToMain(message.trim(), clientId)) },
                            kind = JButtonKind.Primary,
                            size = JButtonSize.Medium,
                            icon = PersonaIcons.handToAI,
                            enabled = message.isNotBlank() && !submitting,
                            loading = submitting,
                            modifier = Modifier.fillMaxWidth().testTag("personal-handoff-send"),
                        )
                    }
                    if (current.conversations.isNotEmpty()) {
                        JSectionHeader(stringResource(R.string.agents_tasks_kernel_handoff_conversations))
                        current.conversations.forEachIndexed { idx, target ->
                            JGroupItem(GroupPosition.of(idx, current.conversations.size)) {
                                JRow(
                                    title = target.title,
                                    subtitle = TasksKernelFormat.formatTimestamp(target.activeAt).takeIf(String::isNotEmpty),
                                    leadingIcon = PersonaIcons.conversation,
                                    onClick = {
                                        submit(
                                            PersonalTodoHandoffInput.Record(
                                                session = target.session,
                                                kind = PersonalTodoHandoffInput.Record.Kind.Conversation,
                                                title = target.title,
                                                clientId = clientId,
                                            ),
                                        )
                                    },
                                    enabled = !submitting,
                                )
                            }
                        }
                    }
                    if (current.targets.isNotEmpty()) {
                        JSectionHeader(stringResource(R.string.agents_tasks_kernel_handoff_agents))
                        current.targets.forEachIndexed { idx, target ->
                            JGroupItem(GroupPosition.of(idx, current.targets.size)) {
                                JRow(
                                    title = target.title,
                                    subtitle = target.machine?.takeIf(String::isNotBlank),
                                    leadingIcon = PersonaIcons.agents,
                                    onClick = {
                                        submit(
                                            PersonalTodoHandoffInput.Record(
                                                session = target.session,
                                                kind = PersonalTodoHandoffInput.Record.Kind.Agent,
                                                title = target.title,
                                                clientId = clientId,
                                            ),
                                        )
                                    },
                                    enabled = !submitting,
                                )
                            }
                        }
                    }
                    if (current.main == null && current.conversations.isEmpty() && current.targets.isEmpty()) {
                        JNotice(
                            text = stringResource(R.string.agents_tasks_kernel_handoff_empty),
                            status = Status.Idle,
                            icon = PersonaIcons.info,
                        )
                    }
                }
            }
            Spacer(Modifier.height(Tokens.Space.xs))
        }
    }
}
