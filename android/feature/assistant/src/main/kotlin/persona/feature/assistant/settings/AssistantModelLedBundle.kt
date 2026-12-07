package persona.feature.assistant.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.state.ToggleableState
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.ModelLedBundleDirectoryItem
import persona.core.contracts.api.ModelLedBundlePreview
import persona.core.contracts.api.ModelLedBundleSettingItem
import persona.core.contracts.api.ModelLedBundleSettingKey
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCheckMark
import persona.core.designsystem.JDivider
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSheet
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R

/**
 * Entry row shown below Task orchestration when already in Model-led mode so owners can apply any
 * remaining companion settings or newly bound project directories without hunting across pages.
 */
@Composable
internal fun AssistantModelLedBundleRow(
    config: AssistantConfig,
    enabled: Boolean,
    loading: Boolean,
    onOpen: () -> Unit,
) {
    val unmet = config.unmetModelLedCompanionCount
    val summary = if (unmet > 0) {
        pluralStringResource(R.plurals.assistant_settings_model_led_bundle_entry_pending, unmet, unmet)
    } else {
        stringResource(R.string.assistant_settings_model_led_bundle_entry_ready)
    }
    JRow(
        title = stringResource(R.string.assistant_settings_model_led_bundle_entry_title),
        modifier = Modifier.testTag("assistant-model-led-bundle-entry"),
        subtitle = summary,
        leadingIcon = PersonaIcons.ai,
        enabled = enabled && !loading,
        onClick = onOpen,
    )
}

/**
 * One-stop Model-led enablement bundle sheet: displays only companion settings not yet at target
 * (old -> recommended) plus unbound valid project directories for tasks.trust, with per-item checkboxes
 * and an explicit "Switch mode only" escape hatch.
 */
@Composable
internal fun AssistantModelLedBundleSheet(
    bundle: ModelLedBundleUiState,
    onDismiss: () -> Unit,
    onApply: (settingKeys: List<ModelLedBundleSettingKey>, directoryKeys: List<String>) -> Unit,
) {
    val preview = bundle.preview ?: return
    val pendingSettings = remember(preview) { preview.pendingSettings }
    val directories = preview.directories
    var selectedSettings by remember(preview) {
        mutableStateOf(pendingSettings.filter { it.defaultChecked }.map { it.key }.toSet())
    }
    var selectedDirs by remember(preview) {
        mutableStateOf(directories.filter { it.defaultChecked }.map { it.key }.toSet())
    }
    LaunchedEffect(preview) {
        selectedSettings = pendingSettings.filter { it.defaultChecked }.map { it.key }.toSet()
        selectedDirs = directories.filter { it.defaultChecked }.map { it.key }.toSet()
    }

    val isTuning = preview.policyAlreadyMet
    val selectedCount = selectedSettings.size + selectedDirs.size
    val title = stringResource(
        if (isTuning) R.string.assistant_settings_model_led_bundle_title_tune
        else R.string.assistant_settings_model_led_bundle_title_switch,
    )

    JSheet(
        onDismiss = onDismiss,
        title = title,
        dismissible = !bundle.applying,
        scrollable = false,
    ) {
        Column(Modifier.fillMaxWidth().testTag("assistant-model-led-bundle-sheet")) {
            LazyColumn(
                modifier = Modifier.fillMaxWidth().weight(1f, fill = false),
                contentPadding = PaddingValues(bottom = Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                item("intro") {
                    Text(
                        text = stringResource(
                            if (isTuning) R.string.assistant_settings_model_led_bundle_intro_tune
                            else R.string.assistant_settings_model_led_bundle_intro_switch,
                        ),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink2,
                    )
                }

                item("settings-header") {
                    Spacer(Modifier.height(Tokens.Space.s))
                    JSectionHeader(stringResource(R.string.assistant_settings_model_led_bundle_section_settings))
                }

                if (preview.alreadyMetSettingsCount > 0) {
                    item("settings-already-met") {
                        Text(
                            text = pluralStringResource(
                                R.plurals.assistant_settings_model_led_bundle_already_met,
                                preview.alreadyMetSettingsCount,
                                preview.alreadyMetSettingsCount,
                            ),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink3,
                        )
                    }
                }

                if (pendingSettings.isEmpty()) {
                    item("settings-empty") {
                        Text(
                            text = stringResource(R.string.assistant_settings_model_led_bundle_all_settings_met),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink3,
                            modifier = Modifier.padding(vertical = Tokens.Space.xs),
                        )
                    }
                } else {
                    itemsIndexed(pendingSettings, key = { _, item -> "setting:${item.key.wire}" }) { index, item ->
                        val checked = item.key in selectedSettings
                        JGroupItem(GroupPosition.of(index, pendingSettings.size)) {
                            BundleSettingRow(
                                item = item,
                                checked = checked,
                                enabled = !bundle.applying,
                                onToggle = {
                                    selectedSettings = if (checked) selectedSettings - item.key else selectedSettings + item.key
                                },
                            )
                        }
                    }
                }

                if (preview.pinnedSettingsCount > 0) {
                    item("settings-pinned") {
                        Text(
                            text = pluralStringResource(
                                R.plurals.assistant_settings_model_led_bundle_pinned,
                                preview.pinnedSettingsCount,
                                preview.pinnedSettingsCount,
                            ),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink3,
                        )
                    }
                }

                item("dirs-header") {
                    Spacer(Modifier.height(Tokens.Space.s))
                    JSectionHeader(stringResource(R.string.assistant_settings_model_led_bundle_section_dirs))
                }

                if (preview.alreadyTrustedCount > 0) {
                    item("dirs-already-trusted") {
                        Text(
                            text = pluralStringResource(
                                R.plurals.assistant_settings_model_led_bundle_dirs_already_trusted,
                                preview.alreadyTrustedCount,
                                preview.alreadyTrustedCount,
                            ),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink3,
                        )
                    }
                }

                if (directories.isEmpty()) {
                    item("dirs-empty") {
                        Text(
                            text = stringResource(R.string.assistant_settings_model_led_bundle_dirs_empty),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink3,
                            modifier = Modifier.padding(vertical = Tokens.Space.xs),
                        )
                    }
                } else {
                    itemsIndexed(directories, key = { _, dir -> "dir:${dir.key}" }) { index, dir ->
                        val checked = dir.key in selectedDirs
                        JGroupItem(GroupPosition.of(index, directories.size)) {
                            BundleDirectoryRow(
                                dir = dir,
                                checked = checked,
                                enabled = !bundle.applying,
                                onToggle = {
                                    selectedDirs = if (checked) selectedDirs - dir.key else selectedDirs + dir.key
                                },
                            )
                        }
                    }
                }

                if (preview.skippedOfflineCount > 0) {
                    item("dirs-skipped-offline") {
                        Text(
                            text = pluralStringResource(
                                R.plurals.assistant_settings_model_led_bundle_dirs_skipped_offline,
                                preview.skippedOfflineCount,
                                preview.skippedOfflineCount,
                            ),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink3,
                        )
                    }
                }

                if (bundle.error != null) {
                    item("error") {
                        Spacer(Modifier.height(Tokens.Space.s))
                        JNotice(
                            text = bundle.error.ifBlank { stringResource(R.string.assistant_settings_save_failed) },
                            status = Status.Error,
                            modifier = Modifier.testTag("assistant-model-led-bundle-error"),
                        )
                    }
                }
            }

            JDivider()
            Spacer(Modifier.height(Tokens.Space.m))

            BundleActionFooter(
                isTuning = isTuning,
                selectedCount = selectedCount,
                applying = bundle.applying,
                onApplySelected = {
                    val chosenSettings = pendingSettings.filter { it.key in selectedSettings }.map { it.key }
                    val chosenDirs = directories.filter { it.key in selectedDirs }.map { it.key }
                    onApply(chosenSettings, chosenDirs)
                },
                onModeOnly = { onApply(emptyList(), emptyList()) },
                onCancel = onDismiss,
            )
        }
    }
}

@Composable
private fun BundleActionFooter(
    isTuning: Boolean,
    selectedCount: Int,
    applying: Boolean,
    onApplySelected: () -> Unit,
    onModeOnly: () -> Unit,
    onCancel: () -> Unit,
) {
    val primaryLabel = when {
        isTuning -> pluralStringResource(R.plurals.assistant_settings_model_led_bundle_apply_selected, selectedCount, selectedCount)
        selectedCount > 0 -> pluralStringResource(R.plurals.assistant_settings_model_led_bundle_enable_apply, selectedCount, selectedCount)
        else -> stringResource(R.string.assistant_settings_model_led_bundle_mode_only)
    }
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        JButton(
            text = primaryLabel,
            onClick = onApplySelected,
            modifier = Modifier.fillMaxWidth().testTag("assistant-model-led-bundle-apply"),
            kind = JButtonKind.Primary,
            size = JButtonSize.Large,
            enabled = !applying && (!isTuning || selectedCount > 0),
            loading = applying,
        )
        if (!isTuning && selectedCount > 0) {
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                JButton(
                    text = stringResource(R.string.assistant_settings_cancel),
                    onClick = onCancel,
                    modifier = Modifier.weight(1f).testTag("assistant-model-led-bundle-cancel"),
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Medium,
                    enabled = !applying,
                )
                JButton(
                    text = stringResource(R.string.assistant_settings_model_led_bundle_mode_only),
                    onClick = onModeOnly,
                    modifier = Modifier.weight(1f).testTag("assistant-model-led-bundle-mode-only"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Medium,
                    enabled = !applying,
                )
            }
        } else {
            JButton(
                text = stringResource(R.string.assistant_settings_cancel),
                onClick = onCancel,
                modifier = Modifier.fillMaxWidth().testTag("assistant-model-led-bundle-cancel"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Medium,
                enabled = !applying,
            )
        }
    }
}

@Composable
private fun BundleSettingRow(
    item: ModelLedBundleSettingItem,
    checked: Boolean,
    enabled: Boolean,
    onToggle: () -> Unit,
) {
    val diff = stringResource(
        R.string.assistant_settings_model_led_bundle_value_change,
        bundleSettingValueLabel(item, item.current),
        bundleSettingValueLabel(item, item.recommended),
    )
    JRow(
        title = bundleSettingTitle(item.key),
        subtitle = stringResource(
            R.string.assistant_settings_model_led_bundle_dir_meta_project,
            diff,
            bundleSettingHint(item.key),
        ),
        modifier = Modifier.testTag("assistant-model-led-bundle-setting-${item.key.wire}"),
        leading = { JCheckMark(ToggleableState(checked)) },
        chevron = false,
        enabled = enabled,
        role = Role.Checkbox,
        titleLines = 2,
        subtitleLines = 3,
        onClick = onToggle,
    )
}

@Composable
private fun BundleDirectoryRow(
    dir: ModelLedBundleDirectoryItem,
    checked: Boolean,
    enabled: Boolean,
    onToggle: () -> Unit,
) {
    val machineLabel = dir.machineName.ifBlank { dir.machine }
    val withProject = if (dir.project.isNotBlank()) {
        stringResource(R.string.assistant_settings_model_led_bundle_dir_meta_project, machineLabel, dir.project)
    } else {
        machineLabel
    }
    val title = if (dir.online) {
        withProject
    } else {
        stringResource(
            R.string.assistant_settings_model_led_bundle_dir_meta_offline,
            withProject,
            stringResource(R.string.assistant_settings_model_led_bundle_dir_offline),
        )
    }
    JRow(
        title = title,
        subtitle = dir.directory,
        modifier = Modifier.testTag("assistant-model-led-bundle-dir-${dir.key}"),
        leading = { JCheckMark(ToggleableState(checked)) },
        chevron = false,
        enabled = enabled,
        role = Role.Checkbox,
        titleLines = 2,
        subtitleLines = 2,
        onClick = onToggle,
    )
}

@Composable
private fun bundleSettingTitle(key: ModelLedBundleSettingKey): String = when (key) {
    ModelLedBundleSettingKey.AgentCardSupervision -> stringResource(R.string.assistant_settings_model_led_bundle_setting_agent_card_supervision)
    ModelLedBundleSettingKey.TaskLessons -> stringResource(R.string.assistant_settings_model_led_bundle_setting_task_lessons)
    ModelLedBundleSettingKey.AutoSupervisionMode -> stringResource(R.string.assistant_settings_model_led_bundle_setting_auto_supervision_mode)
    ModelLedBundleSettingKey.AutopullIdleDirections -> stringResource(R.string.assistant_settings_model_led_bundle_setting_autopull_idle_directions)
    ModelLedBundleSettingKey.SupervisionBatchMinutes -> stringResource(R.string.assistant_settings_model_led_bundle_setting_supervision_batch_minutes)
    is ModelLedBundleSettingKey.Unknown -> key.wire
}

@Composable
private fun bundleSettingHint(key: ModelLedBundleSettingKey): String = when (key) {
    ModelLedBundleSettingKey.AgentCardSupervision -> stringResource(R.string.assistant_settings_model_led_bundle_setting_agent_card_supervision_hint)
    ModelLedBundleSettingKey.TaskLessons -> stringResource(R.string.assistant_settings_model_led_bundle_setting_task_lessons_hint)
    ModelLedBundleSettingKey.AutoSupervisionMode -> stringResource(R.string.assistant_settings_model_led_bundle_setting_auto_supervision_mode_hint)
    ModelLedBundleSettingKey.AutopullIdleDirections -> stringResource(R.string.assistant_settings_model_led_bundle_setting_autopull_idle_directions_hint)
    ModelLedBundleSettingKey.SupervisionBatchMinutes -> stringResource(R.string.assistant_settings_model_led_bundle_setting_supervision_batch_minutes_hint)
    is ModelLedBundleSettingKey.Unknown -> key.wire
}

@Composable
private fun bundleSettingValueLabel(item: ModelLedBundleSettingItem, raw: String): String = when (item.valueKind) {
    "bool" -> stringResource(
        if (raw == "true") R.string.assistant_settings_model_led_bundle_value_on
        else R.string.assistant_settings_model_led_bundle_value_off,
    )
    "minutes" -> {
        val mins = raw.toIntOrNull() ?: 0
        if (mins <= 0) stringResource(R.string.assistant_settings_model_led_bundle_value_immediate)
        else stringResource(R.string.assistant_settings_model_led_bundle_value_minutes, mins)
    }
    else -> when (item.key) {
        ModelLedBundleSettingKey.AgentCardSupervision -> when (raw) {
            "off" -> stringResource(R.string.assistant_settings_model_led_bundle_agent_card_off)
            "main_only" -> stringResource(R.string.assistant_settings_model_led_bundle_agent_card_main_only)
            "supervised" -> stringResource(R.string.assistant_settings_model_led_bundle_agent_card_supervised)
            "all" -> stringResource(R.string.assistant_settings_model_led_bundle_agent_card_all)
            else -> raw
        }
        ModelLedBundleSettingKey.AutoSupervisionMode -> when (raw) {
            "all" -> stringResource(R.string.assistant_settings_auto_supervision_mode_all)
            "outcomes" -> stringResource(R.string.assistant_settings_auto_supervision_mode_outcomes)
            "off" -> stringResource(R.string.assistant_settings_auto_supervision_mode_off)
            else -> raw
        }
        else -> raw
    }
}
