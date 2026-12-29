package persona.spacepro.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Switch
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.spacepro.R
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentState
import persona.spacepro.state.WakeBlock
import persona.spacepro.voice.greeting.MAX_WAKE_GREETING_CHARS

/** One-tap choices; the engine knows how each one is pronounced. */
private val WAKE_PHRASE_PRESETS = listOf(
    "小派小派", // i18n-ignore: spoken wake phrase
    "你好派森", // i18n-ignore: spoken wake phrase
    "小P", // i18n-ignore: spoken wake phrase
    "你好助手", // i18n-ignore: spoken wake phrase
)

/** Settings for the resident headset assistant: the side anchor, connecting at startup, hands-free wake, and the actions Persona may call. */
@Composable
internal fun SpatialResidentAssistantSection(
    resident: SpatialResidentAssistantCoordinator,
    modifier: Modifier = Modifier,
) {
    val state by resident.state.collectAsState()
    Column(modifier = modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
        SwitchRow(
            title = stringResource(R.string.spacepro_resident_anchor_setting),
            subtitle = stringResource(R.string.spacepro_resident_anchor_setting_hint),
            checked = state.anchorEnabled,
            onChange = resident::setAnchorEnabled,
        )
        SwitchRow(
            title = stringResource(R.string.spacepro_resident_boot_setting),
            subtitle = stringResource(R.string.spacepro_resident_boot_setting_hint),
            checked = state.bootStartEnabled,
            onChange = resident::setBootStartEnabled,
        )
        WakeWordSettings(state, resident)
        SwitchRow(
            title = stringResource(R.string.spacepro_resident_tools_setting),
            subtitle = stringResource(R.string.spacepro_resident_tools_setting_hint),
            checked = state.tools.masterEnabled,
            onChange = resident::setToolsMaster,
        )
        if (state.tools.masterEnabled) {
            for (tool in HeadsetPhoneTool.entries.filter { it in resident.supportedTools() }) {
                SwitchRow(
                    title = stringResource(toolLabel(tool)),
                    subtitle = null,
                    checked = tool in state.tools.enabledTools,
                    onChange = { resident.setTool(tool, it) },
                )
            }
        }
    }
}

@Composable
private fun WakeWordSettings(state: SpatialResidentState, resident: SpatialResidentAssistantCoordinator) {
    val config = state.wakeConfig
    SwitchRow(
        title = stringResource(R.string.spacepro_resident_wake_setting),
        subtitle = wakeStatus(state),
        checked = config.wakeWordEnabled,
        onChange = resident::setWakeWordEnabled,
    )
    if (!config.wakeWordEnabled) return
    if (state.wakeSilenced || state.wakeBlock == WakeBlock.Failed) {
        PresetActionPill(
            label = stringResource(R.string.spacepro_resident_wake_retry),
            primary = true,
            onClick = resident::retryWakeListening,
        )
    }
    WakePhraseEditor(config.wakePhrase, state.wakePhraseError, resident)
    SwitchRow(
        title = stringResource(R.string.spacepro_resident_wake_greeting_setting),
        subtitle = stringResource(R.string.spacepro_resident_wake_greeting_setting_hint),
        checked = config.greetingEnabled,
        onChange = resident::setWakeGreetingEnabled,
    )
    if (config.greetingEnabled) WakeGreetingEditor(config.greetingText, resident)
}

/** What hands-free wake is really doing now; "on" alone would hide that nothing is listening. */
@Composable
private fun wakeStatus(state: SpatialResidentState): String = when {
    !state.wakeConfig.wakeWordEnabled -> stringResource(R.string.spacepro_resident_wake_off_hint)
    state.wakeListening -> stringResource(R.string.spacepro_resident_wake_listening, state.wakeConfig.wakePhrase)
    state.wakeBlock == WakeBlock.NotPresent -> stringResource(R.string.spacepro_resident_wake_not_present)
    state.wakeBlock == WakeBlock.NoPermission -> stringResource(R.string.spacepro_resident_wake_no_permission)
    state.wakeSilenced -> stringResource(R.string.spacepro_resident_wake_silenced)
    state.wakeBlock == WakeBlock.MicrophoneInUse -> stringResource(R.string.spacepro_resident_wake_mic_in_use)
    state.wakeBlock == WakeBlock.Failed -> stringResource(R.string.spacepro_resident_wake_failed)
    else -> stringResource(R.string.spacepro_resident_wake_paused)
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun WakePhraseEditor(saved: String, error: String?, resident: SpatialResidentAssistantCoordinator) {
    var draft by rememberSaveable(saved) { mutableStateOf(saved) }
    val changed = draft.trim() != saved
    LaunchedEffect(draft) { resident.checkWakePhrase(draft) }
    DisposableEffect(resident) { onDispose { resident.checkWakePhrase(null) } }

    Column(modifier = Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        SettingLabel(stringResource(R.string.spacepro_resident_wake_phrase))
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            for (preset in WAKE_PHRASE_PRESETS) {
                PresetActionPill(
                    label = preset,
                    primary = preset == saved,
                    onClick = {
                        draft = preset
                        if (preset != saved) {
                            val _ = resident.saveWakePhrase(preset)
                        }
                    },
                )
            }
        }
        EditorRow(value = draft, onChange = { draft = it.take(MAX_WAKE_GREETING_CHARS) }) {
            PresetActionPill(
                label = stringResource(saveLabel(changed)),
                primary = true,
                enabled = changed && error == null,
                onClick = { val _ = resident.saveWakePhrase(draft) },
            )
        }
        Text(
            text = error ?: stringResource(R.string.spacepro_resident_wake_phrase_hint),
            style = spatialMetaStyle(),
            color = if (error != null) LocalSpatialPalette.current.dangerAccent else PicoTheme.colorScheme.labelSecondary,
        )
    }
}

@Composable
private fun WakeGreetingEditor(saved: String, resident: SpatialResidentAssistantCoordinator) {
    var draft by rememberSaveable(saved) { mutableStateOf(saved) }
    val changed = draft.trim() != saved

    Column(modifier = Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        SettingLabel(stringResource(R.string.spacepro_resident_wake_greeting_text))
        EditorRow(value = draft, onChange = { draft = it.take(MAX_WAKE_GREETING_CHARS) }) {
            PresetActionPill(
                label = stringResource(saveLabel(changed)),
                primary = true,
                enabled = changed && draft.isNotBlank(),
                onClick = { val _ = resident.saveWakeGreeting(draft) },
            )
            PresetActionPill(
                label = stringResource(R.string.spacepro_resident_wake_preview),
                primary = false,
                enabled = draft.isNotBlank(),
                onClick = { resident.previewWakeGreeting(draft) },
            )
        }
        Text(
            text = stringResource(R.string.spacepro_resident_wake_greeting_limit, MAX_WAKE_GREETING_CHARS),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
    }
}

private fun saveLabel(changed: Boolean): Int =
    if (changed) R.string.spacepro_resident_wake_save else R.string.spacepro_resident_wake_saved

@Composable
private fun SettingLabel(text: String) {
    Text(text = text, style = spatialSubtitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
}

@Composable
private fun EditorRow(value: String, onChange: (String) -> Unit, buttons: @Composable () -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        TextField(
            value = value,
            onValueChange = onChange,
            singleLine = true,
            modifier = Modifier.weight(1f).defaultMinSize(minHeight = SpatialTokens.CompactHitMin),
        )
        buttons()
    }
}

private fun toolLabel(tool: HeadsetPhoneTool): Int = when (tool) {
    HeadsetPhoneTool.Status -> R.string.spacepro_resident_tool_status
    HeadsetPhoneTool.VolumeSet -> R.string.spacepro_resident_tool_volume
    HeadsetPhoneTool.BrightnessSet -> R.string.spacepro_resident_tool_brightness
    HeadsetPhoneTool.AppOpen -> R.string.spacepro_resident_tool_app
    HeadsetPhoneTool.MediaControl -> R.string.spacepro_resident_tool_media
    HeadsetPhoneTool.TimerStart -> R.string.spacepro_resident_tool_timer
    HeadsetPhoneTool.ScreenshotLatest -> R.string.spacepro_resident_tool_screenshot
    HeadsetPhoneTool.SettingsOpen -> R.string.spacepro_resident_tool_settings
}

@Composable
private fun SwitchRow(title: String, subtitle: String?, checked: Boolean, onChange: (Boolean) -> Unit) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(text = title, style = spatialSubtitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
            if (subtitle != null) {
                Text(text = subtitle, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
            }
        }
        Switch(checked = checked, onCheckedChange = onChange)
    }
}
