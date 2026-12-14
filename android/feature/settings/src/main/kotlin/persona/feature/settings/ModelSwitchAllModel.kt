package persona.feature.settings

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelFollowAcrossAgents
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.api.ModelSwitchAllOutcome
import persona.core.contracts.generated.ModelConversationPicks
import persona.core.contracts.generated.ModelDirectionLead
import persona.core.contracts.generated.ModelDirectionPin
import persona.core.contracts.generated.ModelDirectionPinRequest
import persona.core.contracts.generated.ModelDirectionPins
import persona.core.contracts.generated.ModelSwitchAllRequest
import persona.core.contracts.generated.ModelSwitchAllResult
import persona.core.contracts.generated.ModelSwitchSource
import persona.core.contracts.generated.ModelSwitchSourceGroup
import persona.core.contracts.generated.ModelSwitchSourceTarget
import persona.core.contracts.generated.ModelSwitchTargetKind
import persona.core.contracts.generated.ModelSwitchTiersMode
import persona.core.designsystem.failureReasonText

/**
 * Switch all models (docs/assistant/model-config.md "Switch all models"): the choice, the hub's preview, the switch and
 * its Undo. The hub plans and writes everything; this only gathers the choice and keeps what the hub answered.
 *
 * [revision] is the catalog's overrides_revision as it is now and [reload] reads the catalog again. The hub checks the
 * revision before a preview too, so a 409 reloads the catalog for the new one and asks for a new preview (#30107 review).
 */
internal class ModelSwitchAllModel(
    private val api: ModelConfiguration,
    private val revision: () -> String?,
    private val reload: suspend () -> Unit,
) {
    private val mutable = MutableStateFlow(ModelSwitchAllState())
    val state = mutable.asStateFlow()

    suspend fun loadSources() {
        if (state.value.sources != null) return
        try {
            val response = api.switchSources()
            mutable.update { it.copy(sources = response.sources, balancedSupported = response.balanced == true, error = null) }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) } }
    }

    /**
     * The direction pins and the conversations pinned to their own model (docs/assistant/model-config.md "Direction
     * pins", "Pinning a conversation's model"), so the entry and the page can say how many a switch leaves alone. An
     * older hub has neither: nothing about pins is shown then.
     */
    suspend fun loadPins() {
        val pins = try { api.directionPins() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { null }
        val picks = try { api.conversationPicks() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { null }
        mutable.update { it.copy(pins = pins, picks = picks) }
    }

    fun editPin(draft: ModelPinDraft?) = mutable.update { it.copy(pinDraft = draft) }

    /** assistant.follow_defaults_across_agents and conversation segments; a hub without the setting shows no switch. */
    suspend fun loadAcross() {
        val across = try { api.followAcrossAgents() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { null }
        mutable.update { it.copy(across = across) }
    }

    /**
     * Saves assistant.follow_defaults_across_agents at once: a setting of its own, not part of the switch. The preview
     * no longer answers (conversations on another kind of agent now follow, or keep their agent). Answers what to say
     * when it failed, the switch back where it was.
     */
    suspend fun setAcross(on: Boolean): ResText? {
        val before = state.value.across ?: return null
        if (state.value.acrossBusy || before.on == on) return null
        mutable.update { it.copy(across = before.copy(on = on), acrossBusy = true) }
        return try {
            val saved = api.setFollowAcrossAgents(on)
            mutable.update { it.copy(across = saved, preview = null, previewReplacesBalanced = false) }
            null
        } catch (cancelled: CancellationException) { mutable.update { it.copy(across = before) }; throw cancelled }
        catch (error: Exception) {
            mutable.update { it.copy(across = before) }
            ResText.of(R.string.settings_switch_all_across_save_failed, failureReasonText(error))
        }
        finally { mutable.update { it.copy(acrossBusy = false) } }
    }

    fun toggleConversations() = mutable.update { it.copy(conversationsOpen = !it.conversationsOpen) }

    /** Saves the open pin draft; answers what to say ("Pinned “X” to Y"), or null when it failed (said on the page). */
    suspend fun savePin(sourceName: (String) -> String): ResText? {
        val draft = state.value.pinDraft ?: return null
        if (state.value.pinBusy != null || draft.provider.isBlank()) return null
        mutable.update { it.copy(pinBusy = draft.direction, error = null) }
        return try {
            val pin = api.putDirectionPin(draft.direction, ModelDirectionPinRequest(provider = draft.provider, model = draft.model.ifBlank { null }, effort = draft.effort.ifBlank { null }))
            loadPins()
            mutable.update { it.copy(pinDraft = null, preview = null, previewReplacesBalanced = false) }
            ResText.of(R.string.settings_switch_all_direction_pin_saved, draft.name, pinText(pin, sourceName))
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) }; null }
        finally { mutable.update { it.copy(pinBusy = null) } }
    }

    /** Returns [lead] to the defaults; answers what to say ("“X” now follows the global defaults"), or null on failure. */
    suspend fun clearPin(lead: ModelDirectionLead): ResText? {
        if (state.value.pinBusy != null) return null
        mutable.update { it.copy(pinBusy = lead.directionId.raw, error = null) }
        return try {
            api.deleteDirectionPin(lead.directionId.raw)
            mutable.update { it.copy(pinDraft = it.pinDraft?.takeUnless { d -> d.direction == lead.directionId.raw }, preview = null, previewReplacesBalanced = false) }
            loadPins()
            ResText.of(R.string.settings_switch_all_direction_pin_cleared, directionLeadTitle(lead))
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) }; null }
        finally { mutable.update { it.copy(pinBusy = null) } }
    }

    /** A change to the choice: the preview no longer answers it. */
    fun choose(change: (ModelSwitchAllChoice) -> ModelSwitchAllChoice) =
        mutable.update { it.copy(choice = change(it.choice), preview = null, previewReplacesBalanced = false, error = null) }

    fun pickSource(provider: String) = choose { it.copy(provider = provider, model = "", effort = "") }
    fun pickModel(model: String) = choose { it.copy(model = model, effort = "") }
    fun pickEffort(effort: String) = choose { it.copy(effort = effort) }
    fun pickMode(mode: ModelSwitchAllMode) = choose { it.copy(mode = mode) }
    fun setIncludeTiers(on: Boolean) = choose {
        it.copy(includeTiers = on, replaceBalancedTiers = if (on) it.replaceBalancedTiers else false)
    }
    fun setReplaceBalancedTiers(on: Boolean) = choose {
        if (!it.includeTiers) it else it.copy(replaceBalancedTiers = on)
    }
    fun toggleBalancedSource(provider: String) = choose { choice ->
        val existing = choice.balancedSources.any { it.provider == provider }
        val next = when {
            existing -> choice.balancedSources.filterNot { it.provider == provider }
            choice.balancedSources.size >= 3 -> choice.balancedSources
            else -> choice.balancedSources + ModelBalancedPick(provider)
        }
        choice.copy(balancedSources = next)
    }
    fun pickBalancedModel(provider: String, model: String) = choose { choice ->
        choice.copy(balancedSources = choice.balancedSources.map { if (it.provider == provider) it.copy(model = model) else it })
    }

    suspend fun preview() { val _ = send(dryRun = true) }

    /** True when the switch was written. */
    suspend fun apply(): Boolean = send(dryRun = false)

    private suspend fun send(dryRun: Boolean): Boolean {
        val now = state.value
        val rev = revision()
        if (now.busy != null || !now.canPreview || rev.isNullOrBlank() || (!dryRun && now.preview == null)) return false
        mutable.update { it.copy(busy = if (dryRun) ModelSwitchAllBusy.Preview else ModelSwitchAllBusy.Apply, error = null, undoError = null) }
        val req = now.choice.request(dryRun, rev)
        return try {
            when (val outcome = api.switchAll(req)) {
                is ModelSwitchAllOutcome.Done ->
                    if (dryRun) {
                        mutable.update {
                            it.copy(
                                preview = outcome.result,
                                previewReplacesBalanced = !now.isBalanced && req.tiersMode == ModelSwitchTiersMode.All,
                            )
                        }
                        false
                    } else {
                        mutable.update {
                            it.copy(preview = null, previewReplacesBalanced = false, applied = outcome.result, undone = false, busy = null)
                        }
                        reload()
                        true
                    }
                ModelSwitchAllOutcome.Conflict -> {
                    mutable.update { it.copy(preview = null, previewReplacesBalanced = false, error = ResText.of(R.string.settings_switch_all_conflict)) }
                    reload()
                    false
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(error = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) }; false }
        finally { mutable.update { it.copy(busy = null) } }
    }

    /** Undo with the switch's receipt. A failure is said where Undo is; an expired or outdated receipt takes Undo away. */
    suspend fun undo() {
        val receipt = state.value.applied?.undoReceipt ?: return
        if (state.value.busy != null) return
        mutable.update { it.copy(busy = ModelSwitchAllBusy.Undo, undoError = null) }
        try {
            when (api.restoreOverrides(receipt)) {
                ModelRestoreOutcome.Restored -> {
                    mutable.update { it.copy(applied = null, undone = true) }
                    reload()
                }
                ModelRestoreOutcome.Expired -> mutable.update {
                    it.copy(applied = it.applied?.copy(undoReceipt = null), undoError = ResText.of(R.string.settings_switch_all_undo_expired))
                }
                ModelRestoreOutcome.Conflict -> {
                    mutable.update {
                        it.copy(applied = it.applied?.copy(undoReceipt = null), undoError = ResText.of(R.string.settings_switch_all_undo_conflict))
                    }
                    reload()
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { mutable.update { it.copy(undoError = ResText.of(R.string.settings_src_read_failed, failureReasonText(error))) } }
        finally { mutable.update { it.copy(busy = null) } }
    }
}

internal enum class ModelSwitchAllBusy { Preview, Apply, Undo }

internal enum class ModelSwitchAllMode { Single, Balanced }

internal data class ModelBalancedPick(val provider: String, val model: String = "")

/** A direction pin being set: the lead, its title, the launcher source and an optional model ("" is the source's default),
 *  and the effort the pin already has, kept as it is: the hub replaces the whole pin on save and this editor has no
 *  effort control. */
internal data class ModelPinDraft(val direction: String, val name: String, val provider: String, val model: String = "", val effort: String = "")

/** "Claude Code · claude-small · high": a pin as the page says it. */
internal fun pinText(pin: ModelDirectionPin, sourceName: (String) -> String): String =
    listOfNotNull(sourceName(pin.provider), pin.model, pin.effort).filter(String::isNotBlank).joinToString(" · ")

/** What the person chose; every option is off until they turn it on. */
internal data class ModelSwitchAllChoice(
    val mode: ModelSwitchAllMode = ModelSwitchAllMode.Single,
    val provider: String = "",
    val model: String = "",
    val effort: String = "",
    val balancedSources: List<ModelBalancedPick> = emptyList(),
    val includeOverrides: Boolean = false,
    val includeTiers: Boolean = false,
    val replaceBalancedTiers: Boolean = false,
    val clearRoutines: Boolean = false,
    val followDefaults: Boolean = false,
) {
    fun request(dryRun: Boolean, revision: String) = if (mode == ModelSwitchAllMode.Balanced && balancedSources.isNotEmpty()) {
        ModelSwitchAllRequest(
            provider = balancedSources.first().provider,
            sources = balancedSources.map { ModelSwitchSourceTarget(provider = it.provider, model = it.model.ifBlank { null }) },
            includeOverrides = includeOverrides, includeTiers = true, followDefaults = followDefaults,
            clearRoutineOverrides = clearRoutines, dryRun = dryRun, expectedRevision = revision,
        )
    } else {
        ModelSwitchAllRequest(
            provider = provider, model = model.ifBlank { null }, effort = effort.ifBlank { null },
            includeOverrides = includeOverrides, includeTiers = includeTiers,
            tiersMode = if (includeTiers) {
                if (replaceBalancedTiers) ModelSwitchTiersMode.All else ModelSwitchTiersMode.KeepBalanced
            } else null,
            followDefaults = followDefaults,
            clearRoutineOverrides = clearRoutines, dryRun = dryRun, expectedRevision = revision,
        )
    }
}

internal data class ModelSwitchAllState(
    val sources: List<ModelSwitchSource>? = null,
    /** True when the server advertises balanced-pool support on switch-sources. */
    val balancedSupported: Boolean = false,
    val choice: ModelSwitchAllChoice = ModelSwitchAllChoice(),
    val preview: ModelSwitchAllResult? = null,
    /** True when [preview] came from a single-source request with tiers_mode=all. */
    val previewReplacesBalanced: Boolean = false,
    val applied: ModelSwitchAllResult? = null,
    val undone: Boolean = false,
    val busy: ModelSwitchAllBusy? = null,
    /** Said on the switch page. */
    val error: ResText? = null,
    /** Said on the banner, where Undo is. */
    val undoError: ResText? = null,
    /** The direction pins (and every lead, from a server that lists them); null on an older hub. */
    val pins: ModelDirectionPins? = null,
    /** The conversations with a model of their own, each saying whether it is pinned; null on an older hub. */
    val picks: ModelConversationPicks? = null,
    val pinDraft: ModelPinDraft? = null,
    /** The direction whose pin is being written. */
    val pinBusy: String? = null,
    /** assistant.follow_defaults_across_agents with conversation segments; null on a hub without it. */
    val across: ModelFollowAcrossAgents? = null,
    val acrossBusy: Boolean = false,
    /** The preview's list of conversations that will follow is open (folded by default). */
    val conversationsOpen: Boolean = false,
) {
    /** Current direction leads with a pin: Switch all models skips each one. The hub keeps a former lead's pin but skips
     *  only current leads, so with the server's leads list only theirs count; an older hub without it counts every pin. */
    private val pinnedLeads: Set<persona.core.contracts.generated.SessionID> get() {
        val current = pins?.leads?.map { it.directionId }?.toSet()
        return pins?.pins.orEmpty().map { it.directionId }.filter { current == null || it in current }.toSet()
    }
    val pinnedDirections: Int get() = pinnedLeads.size
    /** Conversations (not pinned direction leads) pinned to their own model: following the defaults skips each one. */
    val pinnedConversations: Int get() {
        val leads = pinnedLeads
        return picks?.conversations.orEmpty().count { it.pinned == true && it.sessionId !in leads }
    }
    /** Launcher sources a direction can be pinned to (the server refuses the rest). */
    val pinSources: List<ModelSwitchSource> get() =
        sources.orEmpty().filter { it.provider.startsWith("launcher.") && it.health != persona.core.contracts.generated.ModelSwitchSourceHealth.Down }
    val isBalanced: Boolean get() = balancedSupported && choice.mode == ModelSwitchAllMode.Balanced
    val balancedLauncherCount: Int get() = choice.balancedSources.count { pick ->
        val group = sources?.firstOrNull { it.provider == pick.provider }?.group
        group == ModelSwitchSourceGroup.Launcher || group == ModelSwitchSourceGroup.Managed
    }
    val canPreview: Boolean get() = if (isBalanced) {
        choice.balancedSources.size in 2..3 && balancedLauncherCount >= 2
    } else {
        choice.provider.isNotBlank()
    }
    val source: ModelSwitchSource? get() = sources?.firstOrNull { it.provider == choice.provider }
    val efforts: List<String> get() = source?.models?.firstOrNull { it.id.raw == choice.model }?.efforts.orEmpty()
    val canApply: Boolean get() = busy == null && preview != null &&
        (preview.changes.isNotEmpty() || preview.conversations.isNotEmpty() || preview.willCreateProfile == true)
    val showsReplaceBalancedPreview: Boolean get() = previewReplacesBalanced &&
        preview?.changes.orEmpty().any { it.kind == ModelSwitchTargetKind.Preset && it.balanced != true }
}

/** Display name of a direction lead: the hub's title when non-blank, else the 8-char short session id. */
internal fun directionLeadTitle(lead: ModelDirectionLead): String =
    lead.title.trim().ifEmpty { lead.directionId.raw.take(8) }
