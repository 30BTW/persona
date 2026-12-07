package persona.feature.assistant.settings

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AutoSupervisionMode
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.ModelLedBundleApplyRequest
import persona.core.contracts.api.ModelLedBundleApplyResult
import persona.core.contracts.api.ModelLedBundleDirectoryItem
import persona.core.contracts.api.ModelLedBundlePreview
import persona.core.contracts.api.ModelLedBundleSettingItem
import persona.core.contracts.api.ModelLedBundleSettingKey
import persona.core.contracts.api.OrchestrationPolicy
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h2600dp")
class AssistantModelLedBundleTest {
    @get:Rule val rule = createComposeRule()
    @After fun reset() = AssistantManagerChoice.reset()

    private val roster = ManagerRoster(
        listOf(HubManager("assistant", "Personal", online = true, isDefault = true)),
        "assistant",
    )

    private fun samplePreview(
        policyAlreadyMet: Boolean = false,
        directories: List<ModelLedBundleDirectoryItem> = listOf(
            ModelLedBundleDirectoryItem(
                key = "m1|/srv/persona|edit",
                machine = "m1",
                machineName = "Workstation",
                directory = "/srv/persona",
                project = "Persona",
                online = true,
                defaultChecked = true,
            ),
            ModelLedBundleDirectoryItem(
                key = "m2|/srv/offline|edit",
                machine = "m2",
                machineName = "BackupBox",
                directory = "/srv/offline",
                project = "Backup",
                online = false,
                defaultChecked = false,
            ),
        ),
        alreadyTrustedCount: Int = 1,
        skippedOfflineCount: Int = 1,
    ) = ModelLedBundlePreview(
        manager = "assistant",
        currentPolicy = if (policyAlreadyMet) "model_led" else "guided",
        targetPolicy = "model_led",
        policyAlreadyMet = policyAlreadyMet,
        settings = listOf(
            ModelLedBundleSettingItem(ModelLedBundleSettingKey.AgentCardSupervision, "assistant.agent_card_supervision", "main_only", "supervised", "enum", false, false, true),
            ModelLedBundleSettingItem(ModelLedBundleSettingKey.TaskLessons, "assistant.task_lessons", "false", "true", "bool", false, false, true),
            ModelLedBundleSettingItem(ModelLedBundleSettingKey.AutoSupervisionMode, "assistant.auto_supervision_mode", "all", "all", "enum", true, false, false),
            ModelLedBundleSettingItem(ModelLedBundleSettingKey.AutopullIdleDirections, "assistant.autopull_idle_directions", "false", "true", "bool", false, false, true),
            ModelLedBundleSettingItem(ModelLedBundleSettingKey.SupervisionBatchMinutes, "assistant.supervision_batch_minutes", "0", "15", "minutes", false, false, true),
        ),
        directories = directories,
        alreadyTrustedCount = alreadyTrustedCount,
        skippedOfflineCount = skippedOfflineCount,
    )

    private class FakeBundleApi(
        var config: AssistantConfig,
        var preview: ModelLedBundlePreview?,
        var applyFailure: Exception? = null,
    ) : AssistantSettingsApi {
        val updates = mutableListOf<AssistantConfigUpdate>()
        val applies = mutableListOf<ModelLedBundleApplyRequest>()

        override suspend fun config(): AssistantConfig = config
        override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
            updates += update
            config = config.copy(orchestrationPolicy = update.orchestrationPolicy ?: config.orchestrationPolicy)
            return config
        }
        override suspend fun modelLedBundlePreview(): ModelLedBundlePreview? = preview
        override suspend fun applyModelLedBundle(request: ModelLedBundleApplyRequest): ModelLedBundleApplyResult {
            applies += request
            applyFailure?.let { throw it }
            config = config.copy(
                orchestrationPolicy = OrchestrationPolicy.ModelLed,
                agentCardSupervision = if (ModelLedBundleSettingKey.AgentCardSupervision in request.settingKeys) "supervised" else config.agentCardSupervision,
                taskLessons = if (ModelLedBundleSettingKey.TaskLessons in request.settingKeys) true else config.taskLessons,
                autoSupervisionMode = if (ModelLedBundleSettingKey.AutoSupervisionMode in request.settingKeys) AutoSupervisionMode.All else config.autoSupervisionMode,
                autopullIdleDirections = if (ModelLedBundleSettingKey.AutopullIdleDirections in request.settingKeys) true else config.autopullIdleDirections,
                supervisionBatchMinutes = if (ModelLedBundleSettingKey.SupervisionBatchMinutes in request.settingKeys) 15 else config.supervisionBatchMinutes,
            )
            return ModelLedBundleApplyResult(
                manager = config.manager ?: "assistant",
                orchestrationPolicy = "model_led",
                agentCardSupervision = config.agentCardSupervision ?: "main_only",
                taskLessons = config.taskLessons ?: false,
                autoSupervisionMode = config.autoSupervisionMode?.wire ?: "all",
                autopullIdleDirections = config.autopullIdleDirections ?: false,
                supervisionBatchMinutes = config.supervisionBatchMinutes ?: 0,
                appliedSettings = request.settingKeys,
                addedTrustKeys = request.directoryKeys,
            )
        }
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun deleteMemory(name: String) {}
    }

    private class BundleHub(
        initialConfig: AssistantConfig,
        var preview: ModelLedBundlePreview?,
        var applyFailure: Exception? = null,
    ) : AssistantManagement by AssistantSettingsManagerTest.Hub(mutableMapOf("assistant" to initialConfig)) {
        var config: AssistantConfig = initialConfig
        val applies = mutableListOf<ModelLedBundleApplyRequest>()

        override fun forManager(manager: String?): AssistantManagement = this
        override suspend fun config(): AssistantConfig = config
        override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
            config = config.copy(orchestrationPolicy = update.orchestrationPolicy ?: config.orchestrationPolicy)
            return config
        }
        override suspend fun modelLedBundlePreview(): ModelLedBundlePreview? = preview
        override suspend fun applyModelLedBundle(request: ModelLedBundleApplyRequest): ModelLedBundleApplyResult {
            applies += request
            applyFailure?.let { throw it }
            config = config.copy(
                orchestrationPolicy = OrchestrationPolicy.ModelLed,
                agentCardSupervision = if (ModelLedBundleSettingKey.AgentCardSupervision in request.settingKeys) "supervised" else config.agentCardSupervision,
                taskLessons = if (ModelLedBundleSettingKey.TaskLessons in request.settingKeys) true else config.taskLessons,
                autopullIdleDirections = if (ModelLedBundleSettingKey.AutopullIdleDirections in request.settingKeys) true else config.autopullIdleDirections,
                supervisionBatchMinutes = if (ModelLedBundleSettingKey.SupervisionBatchMinutes in request.settingKeys) 15 else config.supervisionBatchMinutes,
            )
            return ModelLedBundleApplyResult(
                manager = "assistant",
                orchestrationPolicy = "model_led",
                agentCardSupervision = config.agentCardSupervision ?: "main_only",
                taskLessons = config.taskLessons ?: false,
                autoSupervisionMode = "all",
                autopullIdleDirections = config.autopullIdleDirections ?: false,
                supervisionBatchMinutes = config.supervisionBatchMinutes ?: 0,
                appliedSettings = request.settingKeys,
                addedTrustKeys = request.directoryKeys,
            )
        }
    }

    private val tz = object : TimezoneChoice {
        override val phoneZone: String = "UTC"
        override var followPhone: Boolean = true
    }

    @Test fun stateFallsBackOnOlderHubOrAlreadyMetAndOpensBundleWhenPending() = runTest {
        val baseConfig = AssistantConfig(
            manager = "assistant",
            timezone = "UTC",
            orchestrationPolicy = OrchestrationPolicy.Guided,
            agentCardSupervision = "main_only",
            taskLessons = false,
            autoSupervisionMode = AutoSupervisionMode.All,
            autopullIdleDirections = false,
            supervisionBatchMinutes = 0,
        )

        // Older hub (preview == null) falls back to direct PUT
        val olderApi = FakeBundleApi(baseConfig, preview = null)
        val olderState = AssistantSettingsState(olderApi, tz)
        olderState.load()
        olderState.chooseOrchestrationPolicy(OrchestrationPolicy.ModelLed)
        assertEquals(OrchestrationPolicy.ModelLed, olderState.state.value.config?.effectiveOrchestrationPolicy)
        assertNull(olderState.state.value.modelLedBundle.preview)
        assertEquals(1, olderApi.updates.size)

        // Pending items -> opens bundle sheet without mutating config yet; applying commits selected subset
        val bundleApi = FakeBundleApi(baseConfig, preview = samplePreview())
        val bundleState = AssistantSettingsState(bundleApi, tz)
        bundleState.load()
        bundleState.chooseOrchestrationPolicy(OrchestrationPolicy.ModelLed)
        assertEquals(OrchestrationPolicy.Guided, bundleState.state.value.config?.effectiveOrchestrationPolicy)
        assertEquals(4, bundleState.state.value.modelLedBundle.preview?.pendingSettings?.size)

        bundleState.applyModelLedBundle(
            settingKeys = listOf(ModelLedBundleSettingKey.AgentCardSupervision, ModelLedBundleSettingKey.SupervisionBatchMinutes),
            directoryKeys = listOf("m1|/srv/persona|edit"),
        )
        assertEquals(OrchestrationPolicy.ModelLed, bundleState.state.value.config?.effectiveOrchestrationPolicy)
        assertEquals("supervised", bundleState.state.value.config?.agentCardSupervision)
        assertEquals(15, bundleState.state.value.config?.supervisionBatchMinutes)
        assertEquals(false, bundleState.state.value.config?.taskLessons)
        assertNull(bundleState.state.value.modelLedBundle.preview)

        // Failure keeps sheet open and surfaces error
        val failApi = FakeBundleApi(baseConfig, preview = samplePreview(), applyFailure = IllegalStateException("Store unavailable"))
        val failState = AssistantSettingsState(failApi, tz)
        failState.load()
        failState.chooseOrchestrationPolicy(OrchestrationPolicy.ModelLed)
        failState.applyModelLedBundle(listOf(ModelLedBundleSettingKey.TaskLessons), emptyList())
        assertEquals(OrchestrationPolicy.Guided, failState.state.value.config?.effectiveOrchestrationPolicy)
        assertFalse(failState.state.value.modelLedBundle.applying)
        assertEquals("Store unavailable", failState.state.value.modelLedBundle.error)
    }

    @Test fun composeSheetCoversSelectAllUncheckModeOnlyOfflineDirsAndAllThreeStyles() {
        val hub = BundleHub(
            initialConfig = AssistantConfig(
                manager = "assistant",
                machineId = "server",
                orchestrationPolicy = OrchestrationPolicy.Guided,
                agentCardSupervision = "main_only",
                taskLessons = false,
                autoSupervisionMode = AutoSupervisionMode.All,
                autopullIdleDirections = false,
                supervisionBatchMinutes = 0,
            ),
            preview = samplePreview(),
        )
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(style = style, reduceMotion = true) {
                    AssistantSettingsScreen(hub, emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        // Switch Guided -> Model-led opens the one-stop bundle sheet.
        rule.onNodeWithTag("assistant-orchestration-policy").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Model-led").performClick()
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-model-led-bundle-sheet").assertIsDisplayed()
        // Already-met auto_supervision_mode is omitted from pending rows.
        rule.onAllNodesWithTag("assistant-model-led-bundle-setting-auto_supervision_mode").assertCountEquals(0)
        // Verify rendering across all 3 app styles without crash or overlap.
        for (s in AppStyle.entries) {
            rule.runOnIdle { style = s }
            rule.waitForIdle()
            rule.onNodeWithTag("assistant-model-led-bundle-apply").assertIsDisplayed().assertIsEnabled()
        }

        // Uncheck task_lessons and opt into offline dir, then apply.
        rule.onNodeWithTag("assistant-model-led-bundle-setting-task_lessons").performClick()
        rule.onNodeWithTag("assistant-model-led-bundle-dir-m2|/srv/offline|edit").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-model-led-bundle-apply").performClick()
        rule.waitForIdle()

        assertEquals(1, hub.applies.size)
        assertEquals(
            listOf(
                ModelLedBundleSettingKey.AgentCardSupervision,
                ModelLedBundleSettingKey.AutopullIdleDirections,
                ModelLedBundleSettingKey.SupervisionBatchMinutes,
            ),
            hub.applies.single().settingKeys,
        )
        assertEquals(
            listOf("m1|/srv/persona|edit", "m2|/srv/offline|edit"),
            hub.applies.single().directoryKeys,
        )

        // Now in Model-led mode with 1 unmet setting (task_lessons): entry row appears below orchestration policy.
        rule.onNodeWithTag("assistant-model-led-bundle-entry").performScrollTo().assertIsDisplayed()
        assertTrue(hub.config.effectiveOrchestrationPolicy == OrchestrationPolicy.ModelLed)
    }

    @Test fun composeSheetSupportsModeOnlyAndEmptyDirectoriesState() {
        val hub = BundleHub(
            initialConfig = AssistantConfig(
                manager = "assistant",
                machineId = "server",
                orchestrationPolicy = OrchestrationPolicy.Guided,
                agentCardSupervision = "main_only",
                taskLessons = false,
                autoSupervisionMode = AutoSupervisionMode.All,
                autopullIdleDirections = false,
                supervisionBatchMinutes = 0,
            ),
            preview = samplePreview(directories = emptyList(), alreadyTrustedCount = 0, skippedOfflineCount = 0),
        )
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(style = AppStyle.Brief, reduceMotion = true) {
                    AssistantSettingsScreen(hub, emptyList(), onBack = {})
                }
            }
        }
        AssistantManagerChoice.choose("hub", null, "assistant")
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-orchestration-policy").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Model-led").performClick()
        rule.waitForIdle()

        rule.onNodeWithText("No additional bound project folders need to be trusted.").assertIsDisplayed()
        rule.onNodeWithTag("assistant-model-led-bundle-mode-only").performClick()
        rule.waitForIdle()

        assertEquals(1, hub.applies.size)
        assertEquals(emptyList<ModelLedBundleSettingKey>(), hub.applies.single().settingKeys)
        assertEquals(emptyList<String>(), hub.applies.single().directoryKeys)
        assertEquals(OrchestrationPolicy.ModelLed, hub.config.effectiveOrchestrationPolicy)
    }
}
