package persona.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelProfileTierCandidate
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.ProviderSetup
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JModelSheet
import persona.core.designsystem.JRow
import persona.core.designsystem.Tokens
import persona.core.designsystem.UiText
import persona.core.domain.models.ModelPanel
import persona.core.domain.models.OrchestratorModelLogic

internal data class RoleBindingCatalog(
    val providers: List<ModelProvider>,
    val models: ModelConfiguration,
    val providersApi: ProviderSetup?,
    val machine: String?,
)

private enum class RolePicker { Runtime, Model, Effort, Speed }

@Composable
internal fun RoleBindingFields(
    value: ModelProfileTierCandidate,
    catalog: RoleBindingCatalog,
    enabled: Boolean,
    onChange: (ModelProfileTierCandidate) -> Unit,
) {
    val providerId = "launcher.${value.launcher}"
    val provider = catalog.providers.firstOrNull { it.id == providerId }
    val providerName = provider?.displayName ?: value.launcher.ifBlank { value.runtime.orEmpty() }
    val choices = catalog.providers.filter { it.id.startsWith("launcher.") && (!it.hidden || it.id == providerId) }
    var picker by remember { mutableStateOf<RolePicker?>(null) }
    var refresh by remember(providerId) { mutableIntStateOf(0) }
    var models by remember(providerId) { mutableStateOf<ProviderModels?>(null) }
    var loading by remember(providerId) { mutableStateOf(false) }
    var error by remember(providerId) { mutableStateOf<UiText?>(null) }
    LaunchedEffect(catalog.models, catalog.providersApi, catalog.machine, providerId, refresh) {
        if (value.launcher.isBlank()) return@LaunchedEffect
        loading = true
        error = null
        try {
            when (val result = loadSavedOrLauncherModels(providerId, provider?.kind == "api", catalog.models,
                catalog.providersApi, catalog.machine, refresh > 0)) {
                is ProviderModelLoadResult.Ok -> models = result.list
                is ProviderModelLoadResult.Failed -> error = result.error
            }
        } finally {
            loading = false
        }
    }
    val res = LocalResources.current
    val listed = models?.models.orEmpty()
    val defaultLabel = stringResource(R.string.settings_src_model_provider_default)
    val inheritedModel = provider?.model.orEmpty()
    val activeModel = value.model.orEmpty().ifBlank { models?.localDefault?.model ?: inheritedModel }
    val efforts = profilePickerEffortLevels(providerId, catalog.providers, activeModel, listed, null, value.effort)
    val isOrchestrator = OrchestratorModelLogic.isOrchestratorModelId(activeModel) ||
        OrchestratorModelLogic.isOrchestratorModelRow(findAgentModel(activeModel, listed))
    val showEffort = !isOrchestrator && (efforts.isNotEmpty() || !value.effort.isNullOrBlank())
    val effortLabel = value.effort?.takeIf(String::isNotBlank)?.let { effortDisplayLabel(res, it) }
        ?: stringResource(R.string.settings_src_model_follow_default)
    val speedLabel = tierSpeedDisplayLabel(res, value.speed.orEmpty())
    val targeted = value.launcher.isNotBlank() || !value.runtime.isNullOrBlank() || !value.channel.isNullOrBlank()

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        JGroupItem(GroupPosition.Single) {
            JRow(
                stringResource(R.string.settings_roles_runtime),
                value = providerName.ifBlank { stringResource(R.string.settings_roles_choose_runtime) },
                enabled = enabled && choices.isNotEmpty(),
                onClick = { picker = RolePicker.Runtime },
            )
        }
        if (targeted) {
            val changeModel: (String) -> Unit = { model ->
                if (model != value.model.orEmpty()) onChange(value.copy(model = model, effort = null, orchestrator = null))
            }
            ProfileModelField(
                value = value.model.orEmpty(),
                inheritedModel = inheritedModel,
                defaultLabel = defaultLabel,
                providerName = providerName,
                list = models,
                loading = loading,
                error = error,
                enabled = enabled,
                testTagPrefix = "collaboration-role-model",
                onPickSheet = { picker = RolePicker.Model },
                onChange = changeModel,
                onRetry = { refresh++ },
            )
            if (isOrchestrator) {
                val defaults = OrchestratorModelLogic.resolveRoleDefaults(activeModel, listed,
                    localDefault = models?.localDefault?.takeIf { value.model.isNullOrBlank() })
                OrchestratorPickerSection(
                    config = value.orchestrator,
                    models = listed,
                    defaultPlanner = defaults?.planner,
                    defaultExecutor = defaults?.executor,
                    enabled = enabled,
                    testTagPrefix = "collaboration-role-orchestration",
                    onChange = { onChange(value.copy(orchestrator = it)) },
                )
            }
            if (showEffort) {
                JGroupItem(GroupPosition.of(0, 2)) {
                    JRow(stringResource(R.string.settings_src_model_effort), value = effortLabel,
                        enabled = enabled, onClick = { picker = RolePicker.Effort })
                }
            }
            JGroupItem(if (showEffort) GroupPosition.of(1, 2) else GroupPosition.Single) {
                JRow(stringResource(R.string.settings_model_profiles_tier_speed), value = speedLabel,
                    enabled = enabled, onClick = { picker = RolePicker.Speed })
            }
            if (picker == RolePicker.Model) {
                JModelSheet(
                    note = stringResource(R.string.settings_src_model_sheet_note_default, providerName),
                    models = listed,
                    selected = value.model.orEmpty(),
                    defaultDetail = inheritedModel.takeIf(String::isNotBlank),
                    loading = loading,
                    error = error?.resolve(res),
                    onPick = changeModel,
                    onRefresh = { refresh++ },
                    onDismiss = { picker = null },
                    custom = true,
                    acceptsCustomId = { ModelPanel.typedModelId(it) != null },
                    suggestCustomId = { ModelPanel.suggestModelId(it, listed) },
                )
            }
        }
    }
    when (picker) {
        RolePicker.Runtime -> JActionSheet(choices.map { option ->
            JAction(option.displayName, checked = option.id == providerId) {
                if (option.id != providerId) {
                    onChange(ModelProfileTierCandidate(launcher = option.id.removePrefix("launcher.")))
                }
            }
        }, { picker = null }, title = stringResource(R.string.settings_roles_runtime))
        RolePicker.Effort -> JActionSheet(
            listOf(JAction(stringResource(R.string.settings_src_model_follow_default), checked = value.effort.isNullOrBlank()) {
                onChange(value.copy(effort = null))
            }) + efforts.map { effort ->
                JAction(effortDisplayLabel(res, effort), checked = effort == value.effort) { onChange(value.copy(effort = effort)) }
            }, { picker = null }, title = stringResource(R.string.settings_src_model_effort),
        )
        RolePicker.Speed -> JActionSheet(ModelProfileRules.TIER_SPEEDS.map { speed ->
            val current = value.speed.orEmpty().let { if (it == "standard") "" else it }
            JAction(tierSpeedDisplayLabel(res, speed), checked = speed == current) { onChange(value.copy(speed = speed)) }
        }, { picker = null }, title = stringResource(R.string.settings_model_profiles_tier_speed))
        RolePicker.Model, null -> Unit
    }
}
