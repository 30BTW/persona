package persona.spacepro.state

import persona.core.contracts.ModelPick
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.LauncherDefault
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesUnavailable
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ReadinessMachine
import persona.core.contracts.api.ReadinessProbe
import persona.core.contracts.api.ReadinessStep
import persona.core.contracts.api.ResolvedBinding
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.contracts.api.UnavailableLauncher
import persona.core.contracts.api.hubCodedFailure
import persona.core.domain.models.AgentModelPanel
import persona.core.domain.models.ModelPanel
import persona.core.domain.models.ModelVariantGroups
import persona.core.domain.models.PersonaModelPanel
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/** Raised when a 2xx conversation-switch receipt is malformed or carries another operation_id (R37-P2-19). */
class SpatialUncertainSwitchReceiptException(
    message: String,
    cause: Throwable? = null,
) : Exception(message, cause)

enum class SpatialAssistantModelsTab {
    ModelPicker,
    ModelRoles,
    Readiness,
}

enum class SpatialAssistantModelsNoticeKind {
    ModelPickSaved,
    ModelPickPinned,
    ModelPickUnpinned,
    ModelPickCleared,
    ModelPickClearConfirmed,
    LastGoodRestored,
    SwitchSubmitted,
    RoleSaved,
    RoleDeleted,
    ReadinessProbed,
    ReadinessDismissed,
    ReadinessRestored,
}

enum class SpatialAssistantModelsErrorKind {
    NotSupported,
    RolesUnavailable,
    ReadinessUnavailable,
    Forbidden,
    Conflict,
    Refused,
    ExplicitSwitchRequired,
    SupervisionNotAllowed,
    SwitchUnsupported,
    InvalidRoleId,
    RoleLimitReached,
    DuplicateRoleId,
    InvalidLauncher,
    InvalidModel,
    InvalidRoleText,
    SystemRoleConstraint,
    NoActiveConversation,
    NoLastGood,
    Offline,
    Failed,
}

/**
 * Pending explicit cross-engine / runtime switch awaiting user confirmation.
 * Preserves [request] (`operationId` and `expectedEpoch`) across retries after uncertain failures.
 */
data class SpatialPendingSwitch(
    val sessionKey: SessionKey,
    val manager: String? = null,
    val effectiveManager: String? = null,
    val isMainSession: Boolean = true,
    val targetPick: ModelPick,
    val targetLauncherTitle: String,
    val switchState: ConversationSwitchState,
    val request: ConversationSwitchRequest,
    val sourcePermissionMode: String? = SpatialAssistantModelsModel.normalizePermissionMode(request.permissionMode),
)

/** Editable draft for creating or editing a collaboration model role (`PUT /api/v1/model-roles/{id}`). */
data class SpatialModelRoleDraft(
    val id: String = "",
    val previousId: String? = null,
    val baseRevision: Long? = null,
    val launcher: String = "",
    val model: String = "",
    val effort: String = "",
    val displayName: String = "",
    val description: String = "",
    val inherit: Boolean = false,
    val isDefault: Boolean = false,
    val readonly: Boolean = false,
    val alwaysDelegate: Boolean = false,
)

sealed interface ModelRoleDraftValidation {
    data class Valid(
        val id: String,
        val input: ModelRoleSaveInput,
    ) : ModelRoleDraftValidation

    data class Invalid(val error: SpatialAssistantModelsErrorKind) : ModelRoleDraftValidation
}

/** Resolved model-pick submission produced from current UI draft and launcher policy. */
data class SpatialModelPickSubmission(
    val model: String?,
    val effort: String?,
    val unresolvedFixedModel: Boolean = false,
)

/** Originating scope snapshot carried by UI callbacks so delayed taps across manager/default/pick changes fail safely. */
data class SpatialModelsScopeToken(
    val manager: String?,
    val pinnedManager: String?,
    val sessionKey: SessionKey?,
    val expectedModelPick: ModelPick? = null,
    val verifyModelPick: Boolean = false,
)

/**
 * Wave 43 state slice hosted under Settings › Connection:
 * active conversation model picker + cross-engine switch, collaboration model roles, and readiness probe.
 */
data class SpatialAssistantModelsState(
    val hubGeneration: Long = 0L,
    val loadedManager: String? = null,
    val loadedPinnedManager: String? = null,
    val loadedPinnedManagerEpoch: Long = 0L,
    val loadedSessionKey: SessionKey? = null,
    val loadedMachineId: String? = null,
    val loadedIsMainSession: Boolean? = null,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val busy: Boolean = false,
    // Conversation Model Picker
    val launcherList: AssistantLaunchers? = null,
    val selectedLauncherName: String? = null,
    val selectedLauncherModels: LauncherModels? = null,
    val selectedLauncherModelsError: SpatialAssistantModelsErrorKind? = null,
    val launcherModelsLoading: Boolean = false,
    val lastGood: persona.core.contracts.api.LastGoodSpec? = null,
    val pendingSwitch: SpatialPendingSwitch? = null,
    val switchSubmitting: Boolean = false,
    val clearReconcilePending: Boolean = false,
    // Collaboration Model Roles
    val rolesView: ModelRolesView? = null,
    val rolesSupported: Boolean = true,
    val rolesForbidden: Boolean = false,
    // Readiness Probe
    val readiness: AssistantReadiness? = null,
    val readinessSupported: Boolean = true,
    val readinessForbidden: Boolean = false,
    val readinessProbing: Boolean = false,
    // Feedback
    val feedbackKind: SpatialAssistantModelsNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantModelsErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
)

/**
 * Pure Kotlin validation, canonical [PersonaModelPanel] delegation, error classification,
 * and interactive Demo seeding for Wave 43.
 */
object SpatialAssistantModelsModel {
    const val MAX_ROLE_DISPLAY_NAME_RUNES: Int = 80
    const val MAX_ROLE_DESCRIPTION_RUNES: Int = 500
    const val MAX_PROFILE_VALUE_BYTES: Int = 200
    const val CUSTOM_ROLE_LIMIT: Int = MODEL_ROLE_LIMIT

    fun normalizePermissionMode(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)

    private const val MAX_DETAIL_CHARS: Int = 180

    // Exact match to server `settings.ValidTierName` (`^[a-z0-9_-]{1,24}$`).
    private val ROLE_ID_REGEX = Regex("^[a-z0-9_-]{1,24}$")
    private val READONLY_SAFE_MODES = setOf("", "plan", "readonly")
    private val CONTROL_AND_BIDI_INLINE_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F\\u061C\\u200E\\u200F\\u202A-\\u202E\\u2066-\\u2069]")

    // R33-P2-8: Delegate to the single shared credential redaction implementation in SpatialAssistantGovernanceModel!
    fun redactCredentials(raw: String): String = SpatialAssistantGovernanceModel.redactCredentials(raw)

    fun normalizeManager(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)

    fun isValidRoleId(raw: String): Boolean = ROLE_ID_REGEX.matches(raw.trim())

    fun isValidProfileValue(raw: String): Boolean {
        if (raw.isEmpty()) return true
        if (raw.toByteArray(Charsets.UTF_8).size > MAX_PROFILE_VALUE_BYTES) return false
        if (CONTROL_AND_BIDI_INLINE_REGEX.containsMatchIn(raw)) return false
        return raw.none { ch -> ch.isWhitespace() || ch.code < 0x20 || ch.code == 0x7F }
    }

    /**
     * Conversation model-ID validation aligned with server `proto.ValidModelID` and Android Core
     * `ModelPanel.typedModelId` (up to 256 ASCII bytes, strict model-ID character grammar).
     */
    fun isValidModelId(raw: String): Boolean =
        raw.isNotEmpty() && ModelPanel.typedModelId(raw) == raw

    /**
     * Reconciles an active role-edit identity against a new [rolesView]:
     * - When [rolesView] is present, retains [editingRoleId] iff that role still exists.
     * - When [rolesView] is temporarily null due to a transient fetch error ([rolesSupported] && ![rolesForbidden]),
     *   preserves [editingRoleId] so entered fields & rebasing survive transient reload failures (R18-P2-12).
     */
    fun resolveRoleEditIdAfterViewChange(
        editingRoleId: String?,
        rolesView: ModelRolesView?,
        rolesSupported: Boolean,
        rolesForbidden: Boolean,
    ): String? {
        if (editingRoleId == null) return null
        if (rolesView != null) {
            return if (editingRoleId in rolesView.roles.keys) editingRoleId else null
        }
        return if (!rolesSupported || rolesForbidden) null else editingRoleId
    }

    /** Returns the outdated draft revision when [draft] was captured against an older [ModelRolesView.revision]. */
    fun staleRoleDraftRevision(draft: SpatialModelRoleDraft, currentRevision: Long): Long? =
        draft.baseRevision?.takeIf { it != currentRevision }

    /** Rebases [draft] onto [latestRevision] after user review while preserving all entered role fields. */
    fun rebaseRoleDraftToRevision(draft: SpatialModelRoleDraft, latestRevision: Long): SpatialModelRoleDraft =
        draft.copy(baseRevision = latestRevision)

    fun isExternalLauncher(name: String): Boolean = name.trim().startsWith("persona_ext_")

    fun customRoleCount(view: ModelRolesView?): Int =
        view?.roles?.keys?.count { it != SUPERVISE_ROLE } ?: 0

    /** Canonical ordered role entries: system `supervise` first, then worker roles sorted alphabetically. */
    fun orderedRoles(view: ModelRolesView?): List<Pair<String, ModelRole>> {
        val roles = view?.roles ?: return emptyList()
        return roles.entries
            .sortedWith(compareBy<Map.Entry<String, ModelRole>>({ !it.value.isSystem(it.key) }, { it.key }))
            .map { it.key to it.value }
    }

    /** Strips ASCII/C1 control and bidirectional formatting characters from editable server-provided fields (P2-8). */
    fun sanitizeEditableField(raw: String?): String =
        raw.orEmpty().replace(CONTROL_AND_BIDI_INLINE_REGEX, "")

    /**
     * Exact case-insensitive catalog lookup across `id`, `resolved`, and `aliases` WITHOUT fuzzy vendor-prefix or
     * context-window stripping (R37-P2-21), preferring concrete non-default rows over synthetic `isDefault`.
     */
    fun findExactCatalogModel(
        offeredModels: List<AgentModel>,
        candidate: String?,
    ): AgentModel? {
        val clean = sanitizeEditableField(candidate).trim()
        if (clean.isEmpty()) return null
        val exact = offeredModels.filter { m ->
            m.id.equals(clean, ignoreCase = true) ||
                m.resolved?.equals(clean, ignoreCase = true) == true ||
                m.aliases.any { it.equals(clean, ignoreCase = true) }
        }
        return exact.firstOrNull { !it.isDefault } ?: exact.firstOrNull()
    }

    /**
     * Matches a catalog model using canonical `AgentModelPanel.currentModelRow` precedence
     * (exact case-insensitive match across `id`/`resolved`/`aliases`, else `ModelPanel.isCurrentModel`,
     * preferring concrete non-default rows over synthetic `default`), plus `ModelVariantGroups.effortOfModel`
     * fallback for folded effort-suffixed models.
     */
    fun findCatalogModel(
        offeredModels: List<AgentModel>,
        candidate: String?,
    ): AgentModel? {
        val clean = sanitizeEditableField(candidate).trim()
        if (clean.isEmpty()) return null
        AgentModelPanel.currentModelRow(offeredModels, clean)?.let { return it }
        val variantHits = offeredModels.filter { ModelVariantGroups.effortOfModel(it, clean) != null }
        return variantHits.firstOrNull { !it.isDefault } ?: variantHits.firstOrNull()
    }

    /**
     * Resolves initial thinking effort for a saved pick, restoring the implied effort of folded
     * `effortModels` / `effortOptions` aliases via `ModelVariantGroups.effortOfModel` (matching `PersonaModelPanel.kt:421`).
     */
    fun resolveInitialEffortDraft(
        savedModel: String?,
        savedEffort: String?,
        offeredModels: List<AgentModel>,
    ): String {
        val cleanModel = sanitizeEditableField(savedModel).trim()
        val matched = if (cleanModel.isNotEmpty()) findCatalogModel(offeredModels, cleanModel) else null
        val implied = ModelVariantGroups.effortOfModel(matched, cleanModel)
        return sanitizeEditableField(implied ?: savedEffort).trim()
    }

    /**
     * Resolves the draft effort when the user taps a catalog model row, preserving a valid saved effort
     * (such as `"none"`) when reselecting the unchanged remembered `custom = true` model (R18-P2-9).
     */
    fun resolveEffortOnCatalogModelSelect(
        launcherModels: LauncherModels?,
        selectedModel: AgentModel,
        currentDraftEffort: String,
        savedPickModel: String?,
        savedPickEffort: String?,
    ): String {
        val rule = launcherModels?.effortRule?.trim()?.lowercase()
        if (rule == "none") return ""
        val validEfforts = selectableEffortsFor(
            launcherModels = launcherModels,
            selectedAgentModel = selectedModel,
            isTypedCustomModel = selectedModel.custom,
        )
        val cleanDraft = sanitizeEditableField(currentDraftEffort).trim()
        if (cleanDraft.isNotEmpty() && cleanDraft in validEfforts) return cleanDraft
        val cleanSavedModel = sanitizeEditableField(savedPickModel).trim()
        val cleanSavedEffort = sanitizeEditableField(savedPickEffort).trim()
        val unchangedRememberedCustom = selectedModel.custom &&
            cleanSavedModel.isNotEmpty() &&
            ModelPanel.sameLauncherModel(selectedModel.id, cleanSavedModel) &&
            rule != "listed" &&
            cleanSavedEffort.isNotEmpty() &&
            cleanSavedEffort.lowercase() in VALID_PICK_EFFORTS
        if (unchangedRememberedCustom && (cleanDraft.isEmpty() || cleanDraft == cleanSavedEffort)) {
            return cleanSavedEffort
        }
        return selectedModel.defaultEffort
            ?.takeIf { it.isNotBlank() && isValidProfileValue(it) && it in validEfforts }
            .orEmpty()
    }

    /**
     * Resolves initial `(draftModelId, customModelInput)` for the active session's saved model pick.
     * Matches catalog rows by exact ID, `resolved`, or `aliases`; when typed models are allowed and
     * [savedModel] is not in [offeredModels], places it into `customModelInput` so pressing Apply
     * without changes preserves the custom model rather than clearing it.
     */
    /**
     * R39-P2-15: True when [raw] carries an explicit vendor routing prefix (`vendor/m`) or context qualifier (`m[1m]`)
     * that `ModelPanel.sameLauncherModel` would otherwise strip during fuzzy matching.
     */
    internal fun hasExplicitModelQualifier(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return false
        return '/' in trimmed || trimmed.endsWith("[1m]", ignoreCase = true)
    }

    fun resolveInitialModelDraft(
        savedModel: String?,
        offeredModels: List<AgentModel>,
        allowTypedModels: Boolean,
        catalogLoading: Boolean = false,
    ): Pair<String, String> {
        val cleanModel = sanitizeEditableField(savedModel).trim()
        if (cleanModel.isEmpty()) return "" to ""
        // R37-P2-21 / R39-P2-15: Match catalog rows strictly by exact ID/resolved/alias or exact folded effort variant
        // whenever typed/passthrough IDs are allowed OR the saved model carries an explicit qualifier (`vendor/m`,
        // `m[1m]`), so a passthrough-to-fixed policy flip NEVER fuzzy-collapses a saved qualified ID onto base row `m`!
        val requireExact = (!catalogLoading && allowTypedModels) || hasExplicitModelQualifier(cleanModel)
        val matched = if (requireExact) {
            findExactCatalogModel(offeredModels, cleanModel)
                ?: offeredModels.filter { ModelVariantGroups.effortOfModel(it, cleanModel) != null }
                    .let { hits -> hits.firstOrNull { !it.isDefault } ?: hits.firstOrNull() }
        } else {
            findCatalogModel(offeredModels, cleanModel)
        }
        if (matched != null) return matched.id to ""
        return if (!catalogLoading && allowTypedModels) {
            "" to cleanModel
        } else {
            cleanModel to ""
        }
    }

    fun draftFromRole(
        id: String,
        role: ModelRole,
        isDefault: Boolean,
        baseRevision: Long? = null,
    ): SpatialModelRoleDraft {
        val system = role.isSystem(id)
        return SpatialModelRoleDraft(
            id = sanitizeEditableField(id),
            previousId = id,
            baseRevision = baseRevision,
            launcher = sanitizeEditableField(role.tier.launcher),
            model = sanitizeEditableField(role.tier.model),
            effort = sanitizeEditableField(role.tier.effort),
            displayName = sanitizeEditableField(role.tier.displayName),
            description = sanitizeEditableField(role.tier.description),
            inherit = system && role.inherit,
            isDefault = !system && isDefault,
            readonly = !system && role.tier.readonly == true,
            alwaysDelegate = !system && role.tier.delegationMode == "always",
        )
    }

    /**
     * Validates a collaboration model role draft against server contracts (`model_roles.go`, `model_profiles_edit.go`,
     * `role_contract_test.go`) and builds a wire-ready [ModelRoleSaveInput] that preserves untouched preset fields.
     */
    fun validateRoleDraft(
        existingView: ModelRolesView,
        existingId: String?,
        draft: SpatialModelRoleDraft,
    ): ModelRoleDraftValidation {
        val cleanId = draft.id.trim()
        val cleanPrev = existingId?.trim()?.takeIf(String::isNotEmpty)
        if (!isValidRoleId(cleanId)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleId)
        }
        val isSupervise = cleanId == SUPERVISE_ROLE
        val wasSupervise = cleanPrev == SUPERVISE_ROLE
        if (wasSupervise && !isSupervise) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (isSupervise && cleanPrev != null && cleanPrev != SUPERVISE_ROLE) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (isSupervise && (draft.isDefault || draft.readonly || draft.alwaysDelegate)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }
        if (!isSupervise && draft.inherit) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint)
        }

        // Duplicate ID check when creating or renaming into an existing handle.
        val isRename = cleanPrev != null && cleanPrev != cleanId
        val isCreate = cleanPrev == null
        if ((isCreate || isRename) && existingView.roles.containsKey(cleanId)) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.DuplicateRoleId)
        }
        // Server enforces MaxModelTiers (12) on custom (non-supervise) roles.
        if (isCreate && !isSupervise && customRoleCount(existingView) >= CUSTOM_ROLE_LIMIT) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.RoleLimitReached)
        }

        val cleanDisplayName = draft.displayName.trim()
        if (cleanDisplayName.codePointCount(0, cleanDisplayName.length) > MAX_ROLE_DISPLAY_NAME_RUNES ||
            CONTROL_AND_BIDI_INLINE_REGEX.containsMatchIn(cleanDisplayName)
        ) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleText)
        }
        val cleanDescription = draft.description.trim()
        if (cleanDescription.codePointCount(0, cleanDescription.length) > MAX_ROLE_DESCRIPTION_RUNES ||
            CONTROL_AND_BIDI_INLINE_REGEX.containsMatchIn(cleanDescription)
        ) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleText)
        }

        val cleanLauncher = draft.launcher.trim()
        val cleanModel = draft.model.trim()
        val cleanEffort = draft.effort.trim()
        val inheritSupervise = isSupervise && draft.inherit
        if (!inheritSupervise) {
            if (cleanLauncher.isEmpty() || !isValidProfileValue(cleanLauncher) || isExternalLauncher(cleanLauncher)) {
                return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidLauncher)
            }
            if (!isValidProfileValue(cleanModel) || !isValidProfileValue(cleanEffort)) {
                return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidModel)
            }
        }

        val existingRole = cleanPrev?.let { existingView.roles[it] }
        val baseTier = existingRole?.tier ?: ModelProfileTier()
        val launcherChanged = existingRole != null && baseTier.launcher != cleanLauncher

        val effectivePermissionMode = sanitizePermissionMode(
            raw = baseTier.permissionMode,
            readonly = !isSupervise && draft.readonly,
        )
        // Server `ModelTier.Normalize()` overwrites flat fields from `candidates[0]` whenever `candidates` is non-empty.
        // Keep `candidates[0]` synchronized with our edited primary launcher/model/effort and sanitize permissions for readonly.
        val updatedCandidates = if (inheritSupervise) {
            emptyList()
        } else if (baseTier.candidates.isNotEmpty()) {
            baseTier.candidates.mapIndexed { idx, candidate ->
                if (idx == 0) {
                    candidate.copy(
                        launcher = cleanLauncher,
                        model = cleanModel.ifEmpty { null },
                        effort = cleanEffort.ifEmpty { null },
                        runtime = if (launcherChanged) null else candidate.runtime,
                        channel = if (launcherChanged) null else candidate.channel,
                        speed = if (launcherChanged) null else candidate.speed,
                        orchestrator = if (launcherChanged) null else candidate.orchestrator,
                        permissionMode = sanitizePermissionMode(candidate.permissionMode, !isSupervise && draft.readonly),
                    )
                } else {
                    candidate.copy(
                        permissionMode = sanitizePermissionMode(candidate.permissionMode, !isSupervise && draft.readonly),
                    )
                }
            }
        } else {
            emptyList()
        }

        val tier = baseTier.copy(
            launcher = if (inheritSupervise) "" else cleanLauncher,
            model = if (inheritSupervise) null else cleanModel.ifEmpty { null },
            effort = if (inheritSupervise) null else cleanEffort.ifEmpty { null },
            runtime = if (inheritSupervise || launcherChanged) null else baseTier.runtime,
            channel = if (inheritSupervise || launcherChanged) null else baseTier.channel,
            speed = if (inheritSupervise || launcherChanged) null else baseTier.speed,
            orchestrator = if (inheritSupervise || launcherChanged) null else baseTier.orchestrator,
            permissionMode = if (inheritSupervise) null else effectivePermissionMode,
            displayName = cleanDisplayName.ifEmpty { null },
            description = cleanDescription.ifEmpty { null },
            candidates = updatedCandidates,
            delegationMode = if (!isSupervise && draft.alwaysDelegate) "always" else "",
            readonly = !isSupervise && draft.readonly,
        )

        val wasDefault = existingView.defaultRole == (cleanPrev ?: cleanId)
        val defaultPatch: Boolean? = when {
            isSupervise -> null
            draft.isDefault -> true
            wasDefault -> false
            else -> null
        }

        // P1-6: Reject submitting a draft captured against an older revision instead of silently overwriting remote edits.
        if (draft.baseRevision != null && draft.baseRevision != existingView.revision) {
            return ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.Conflict)
        }
        return ModelRoleDraftValidation.Valid(
            id = cleanId,
            input = ModelRoleSaveInput(
                revision = draft.baseRevision ?: existingView.revision,
                tier = tier,
                previousId = if (isRename) cleanPrev else null,
                inherit = inheritSupervise,
                default = defaultPatch,
            ),
        )
    }

    private fun sanitizePermissionMode(raw: String?, readonly: Boolean): String? {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return null
        if (readonly && trimmed !in READONLY_SAFE_MODES) return null
        return trimmed
    }

    /** True when selecting [targetLauncher] for [session] requires an explicit logical-conversation switch. */
    fun requiresExplicitSwitch(session: Session, targetLauncher: AgentLauncher): Boolean {
        val engine = AgentModelPanel.launcherEngine(targetLauncher.name, targetLauncher.agentType)
        return PersonaModelPanel.switchNeeded(session, targetLauncher, engine)
    }

    /** Resolves current effective model setup for [session] using canonical [PersonaModelPanel.setup]. */
    fun resolveCurrentSetup(
        session: Session?,
        isMain: Boolean,
        hubFeatures: Set<String>,
        demoMode: Boolean,
        launcherList: AssistantLaunchers?,
    ): PersonaModelPanel.Setup = PersonaModelPanel.setup(
        chat = PersonaModelPanel.Chat(
            session = session,
            isMain = isMain,
            kept = demoMode || PersonaModelPanel.MODEL_PICK in hubFeatures,
            followsDefault = isMain,
        ),
        info = launcherList,
    )

    val STANDARD_EFFORTS: List<String> = listOf("low", "medium", "high", "xhigh", "max")
    val CODEX_EFFORTS: List<String> = listOf("minimal", "low", "medium", "high", "xhigh", "max", "ultra")
    val VALID_PICK_EFFORTS: Set<String> = setOf("auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra")

    /**
     * Mirrors `server/internal/assistant/models/model_pick.go` + `models_custom.go` (`takesTypedModel`):
     * respects launcher locking, fixed policy, external launchers, and per-agent typed-model support
     * (including when `launcherModels` is null using the selected launcher's known [launcherAgent]).
     */
    fun allowsTypedModel(
        hubFeatures: Set<String>,
        launcherModels: LauncherModels?,
        demoMode: Boolean,
        launcherName: String? = null,
        launcherAgent: String? = null,
    ): Boolean {
        if (!launcherName.isNullOrBlank() && isExternalLauncher(launcherName)) return false
        val effectiveAgent = launcherModels?.agent?.trim()?.takeIf(String::isNotEmpty)
            ?: launcherAgent?.trim()?.takeIf(String::isNotEmpty)
        if (launcherModels != null) {
            if (!launcherModels.locked.isNullOrBlank()) return false
            if (launcherModels.modelPolicy.equals("fixed", ignoreCase = true)) return false
            if (launcherModels.modelPolicy.equals("passthrough", ignoreCase = true)) return true
            if (effectiveAgent.equals("agy", ignoreCase = true) && launcherModels.models.isNotEmpty()) {
                return false
            }
            val agentSupportsTyped = effectiveAgent.equals("claude", ignoreCase = true) ||
                effectiveAgent.equals("codex", ignoreCase = true)
            return (demoMode || PersonaModelPanel.TYPED_MODELS in hubFeatures) && agentSupportsTyped
        }
        // Missing catalog fallback: still respect the selected launcher's known agent type!
        val fallbackAgentSupportsTyped = effectiveAgent == null ||
            effectiveAgent.equals("claude", ignoreCase = true) ||
            effectiveAgent.equals("codex", ignoreCase = true)
        return (demoMode || PersonaModelPanel.TYPED_MODELS in hubFeatures) && fallbackAgentSupportsTyped
    }

    /**
     * Resolves selectable thinking efforts honoring `LauncherModels.effortRule` (`proto/launcher.go:256-266`):
     * - `"none"`: no effort accepted
     * - `"listed"`: only efforts explicitly listed on the catalog model
     * - `"any"` (or legacy `claude`/`codex` custom/unlisted model): listed efforts, or standard fallback levels
     */
    fun selectableEffortsFor(
        launcherModels: LauncherModels?,
        selectedAgentModel: AgentModel?,
        isTypedCustomModel: Boolean,
    ): List<String> {
        val rule = launcherModels?.effortRule?.trim()?.lowercase()
        if (rule == "none") return emptyList()
        if (!isTypedCustomModel && selectedAgentModel != null && !selectedAgentModel.custom) {
            val rawListed = selectedAgentModel.selectableEfforts.ifEmpty {
                selectedAgentModel.effortModels?.keys?.toList().orEmpty()
            }
            val listed = rawListed.filter {
                it.isNotBlank() && isValidProfileValue(it)
            }
            if (listed.isNotEmpty()) return listed
            if (rule == "listed") return emptyList()
            if (rule == "any") return fallbackEffortsForAgent(launcherModels.agent)
            return emptyList()
        }
        if (rule == "listed") return emptyList()
        val agent = launcherModels?.agent?.trim()?.lowercase().orEmpty()
        if (rule == "any" || (rule == null && (agent == "claude" || agent == "codex"))) {
            return fallbackEffortsForAgent(agent)
        }
        return emptyList()
    }

    /**
     * R38-P2-13 / R38-P2-14: Unified catalog-model resolver shared between picker effort controls and submission.
     * Whenever the user has an explicit typed custom model input (`cleanCustomInput.isNotEmpty()`), ALWAYS match
     * strictly by exact ID/resolved/alias or exact folded effort variant — even if the launcher subsequently switched
     * from passthrough to fixed policy — so qualified IDs (`vendor/m`, `m[1m]`) are NEVER fuzzy-collapsed onto a
     * default row `m` and effort controls NEVER disagree with submission!
     */
    fun resolveCatalogModelForDraft(
        offeredModels: List<AgentModel>,
        cleanCustomInput: String,
        cleanDraftModel: String,
        isLauncherLocked: Boolean,
    ): AgentModel? {
        if (isLauncherLocked) return null
        if (cleanCustomInput.isNotEmpty()) {
            return findExactCatalogModel(offeredModels, cleanCustomInput)
                ?: offeredModels.filter { ModelVariantGroups.effortOfModel(it, cleanCustomInput) != null }
                    .let { hits -> hits.firstOrNull { !it.isDefault } ?: hits.firstOrNull() }
        }
        // R39-P2-15: Also enforce exact matching for qualified saved draft IDs (`vendor/m`, `m[1m]`) retained across
        // a passthrough-to-fixed policy transition so effort-only edits can NEVER collapse them onto default row `m`!
        if (hasExplicitModelQualifier(cleanDraftModel)) {
            return findExactCatalogModel(offeredModels, cleanDraftModel)
                ?: offeredModels.filter { ModelVariantGroups.effortOfModel(it, cleanDraftModel) != null }
                    .let { hits -> hits.firstOrNull { !it.isDefault } ?: hits.firstOrNull() }
        }
        return findCatalogModel(offeredModels, cleanDraftModel)
    }

    /**
     * Computes model & effort to submit on Apply, respecting launcher lock/policy, catalog alias/resolved
     * equivalence (`ModelPanel.isCurrentModel`), remembered `custom = true` catalog rows, and preserving an
     * unchanged custom model's valid pick effort (`VALID_PICK_EFFORTS`, including `"none"` / `"auto"`).
     * Never silently collapses an unresolved non-empty fixed-catalog draft into `null` (launcher default).
     */
    fun resolveSubmissionModelAndEffort(
        launcherModels: LauncherModels?,
        offeredModels: List<AgentModel>,
        allowTypedModels: Boolean,
        draftModelId: String,
        customModelInput: String,
        draftEffort: String,
        savedPickModel: String?,
        savedPickEffort: String?,
    ): SpatialModelPickSubmission {
        val isLocked = !launcherModels?.locked.isNullOrBlank()
        val cleanCustomInput = sanitizeEditableField(customModelInput).trim()
        val typedModel = if (!isLocked && allowTypedModels) {
            cleanCustomInput
        } else {
            ""
        }
        val cleanDraftModel = sanitizeEditableField(draftModelId).trim()
        // R19-P2-5 / R20-P2-3 / R21-P2-10 / R37-P2-21 / R38-P2-13 / R38-P2-14: Share one exact catalog match across
        // UI effort pills and submission; never fuzzy-collapse explicit typed models (`vendor/m`, `m[1m]`) onto a
        // base/default catalog row even after a passthrough-to-fixed policy transition!
        val effectiveCandidate = cleanCustomInput.ifEmpty { cleanDraftModel }
        val matchedCatalog = resolveCatalogModelForDraft(
            offeredModels = offeredModels,
            cleanCustomInput = cleanCustomInput,
            cleanDraftModel = cleanDraftModel,
            isLauncherLocked = isLocked,
        )
        val unresolvedFixed = when {
            isLocked -> effectiveCandidate.isNotEmpty()
            cleanCustomInput.isNotEmpty() -> !allowTypedModels && matchedCatalog == null
            cleanDraftModel.isNotEmpty() -> matchedCatalog == null
            else -> false
        }
        if (unresolvedFixed) {
            return SpatialModelPickSubmission(model = null, effort = null, unresolvedFixedModel = true)
        }
        val validCatalogModel = matchedCatalog?.id.orEmpty()
        val effectiveModel = typedModel.ifEmpty { validCatalogModel }
        val selectedAgentModel = if (typedModel.isNotEmpty()) {
            matchedCatalog
        } else {
            matchedCatalog ?: offeredModels.firstOrNull { it.isDefault }
        }
        val isCustomModel = (typedModel.isNotEmpty() && (selectedAgentModel == null || selectedAgentModel.custom)) ||
            (selectedAgentModel?.custom == true)
        val efforts = selectableEffortsFor(launcherModels, selectedAgentModel, isCustomModel)
        val rule = launcherModels?.effortRule?.trim()?.lowercase()
        val rawDraftEffort = sanitizeEditableField(draftEffort).trim()
        // R18-P2-8: Restore implied effort if effectiveCandidate is a folded effort-suffixed alias with empty draftEffort.
        val impliedDraftEffort = if (rawDraftEffort.isEmpty() && matchedCatalog != null) {
            ModelVariantGroups.effortOfModel(matchedCatalog, effectiveCandidate)
                ?.let(::sanitizeEditableField)
                ?.trim()
                .orEmpty()
        } else {
            ""
        }
        val cleanDraftEffort = rawDraftEffort.ifEmpty { impliedDraftEffort }
        val cleanSavedModel = sanitizeEditableField(savedPickModel).trim()
        val cleanSavedEffort = sanitizeEditableField(savedPickEffort).trim()
        val unchangedCustomModel = isCustomModel &&
            effectiveModel.isNotEmpty() &&
            ModelPanel.sameLauncherModel(effectiveModel, cleanSavedModel)
        val effectiveEffort = when {
            rule == "none" -> null
            cleanDraftEffort.isNotBlank() && cleanDraftEffort in efforts -> cleanDraftEffort
            unchangedCustomModel &&
                cleanSavedEffort.isNotBlank() &&
                cleanDraftEffort == cleanSavedEffort &&
                rule != "listed" &&
                cleanSavedEffort.lowercase() in VALID_PICK_EFFORTS -> cleanSavedEffort
            else -> null
        }
        // R21-P2-11 / R37-P2-21: Restrict default wire-model omission (`null`) strictly to an actual default-row
        // catalog selection (`typedModel.isEmpty()`), NEVER discarding an explicitly typed passthrough model ID!
        val matchesDefaultRow = typedModel.isEmpty() &&
            selectedAgentModel?.isDefault == true &&
            effectiveModel.isNotEmpty() &&
            matchedCatalog?.id == selectedAgentModel.id
        val wireModel = effectiveModel.takeIf { it.isNotBlank() && !matchesDefaultRow }
        return SpatialModelPickSubmission(
            model = wireModel,
            effort = effectiveEffort,
            unresolvedFixedModel = false,
        )
    }

    private fun fallbackEffortsForAgent(agent: String?): List<String> =
        when (agent?.trim()?.lowercase()) {
            "codex", "traex", "cursor" -> CODEX_EFFORTS
            else -> STANDARD_EFFORTS
        }

    private val CONTROL_AND_BIDI_MULTILINE_REGEX = Regex("[\\u0000-\\u0008\\u000B\\u000C\\u000E-\\u001F\\u007F-\\u009F\\u061C\\u200E\\u200F\\u202A-\\u202E\\u2066-\\u2069]")

    fun sanitizeDetail(raw: String?): String? {
        // R38-P2-15: Redact multiline headers BEFORE collapsing newlines so Cookie/Set-Cookie headers mask completely!
        val cleaned = raw
            ?.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " ")
            ?.let(::redactCredentials)
            ?.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
            ?.replace(Regex("\\s+"), " ")
            ?.trim()
            ?.take(MAX_DETAIL_CHARS)
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    /**
     * R26-P2-7 / R38-P2-15: Sanitizes model IDs, launcher titles, and efforts for display WITHOUT 180-character truncation so
     * valid 256-character model IDs sharing a long prefix remain fully distinguishable in picker pills, active setup,
     * last-good recovery, and explicit switch confirmation.
     */
    fun sanitizeModelTarget(raw: String?): String? {
        val cleaned = raw
            ?.replace(CONTROL_AND_BIDI_MULTILINE_REGEX, " ")
            ?.let(::redactCredentials)
            ?.replace(CONTROL_AND_BIDI_INLINE_REGEX, " ")
            ?.replace(Regex("\\s+"), " ")
            ?.trim()
        return cleaned?.takeIf(String::isNotEmpty)
    }

    /**
     * R27-P2-7: Formats a selectable model catalog pill label without losing snapshot dates, routing prefixes,
     * or other canonical ID qualifiers stripped by shared `AgentModel.label` formatting.
     */
    fun formatCatalogModelPillLabel(model: AgentModel): String {
        val safeLabel = sanitizeModelTarget(model.label)
        val safeId = sanitizeModelTarget(model.id)
        return when {
            safeId == null -> safeLabel ?: ""
            safeLabel == null || safeLabel.equals(safeId, ignoreCase = true) -> safeId
            else -> "$safeLabel · $safeId"
        }
    }

    /**
     * R27-P2-7: Formats `(providerLabel, modelLabel)` for the collapsed setup summary without 180-char truncation.
     */
    fun formatCollapsedSetupLabels(
        rawProvider: String?,
        rawModel: String?,
        defaultProviderLabel: String,
        defaultModelLabel: String,
    ): Pair<String, String> {
        val provider = sanitizeModelTarget(rawProvider) ?: defaultProviderLabel
        val model = sanitizeModelTarget(rawModel) ?: defaultModelLabel
        return provider to model
    }

    /**
     * R28-P2-11: Formats role binding summary (provider/launcher, model, effort) WITHOUT 180-char truncation so
     * valid 200-byte effort/launcher values and 256-byte model IDs remain strictly distinguishable.
     */
    fun formatRoleBindingSummary(
        role: ModelRole,
        isSystem: Boolean,
        formatInheritResolved: (String) -> String,
        inheritBadge: String,
    ): String = if (isSystem && role.inherit) {
        val eff = role.resolved
        val resolvedText = listOfNotNull(
            sanitizeModelTarget(eff?.provider),
            sanitizeModelTarget(eff?.model),
            sanitizeModelTarget(eff?.effort),
        ).joinToString(" · ")
        if (resolvedText.isNotBlank()) formatInheritResolved(resolvedText) else inheritBadge
    } else {
        listOfNotNull(
            sanitizeModelTarget(role.tier.launcher),
            sanitizeModelTarget(role.tier.model),
            sanitizeModelTarget(role.tier.effort),
        ).joinToString(" · ")
    }

    /** R28-P2-11: Formats readiness launcher identifier without 180-char truncation. */
    fun formatReadinessLauncher(rawLauncher: String?): String? = sanitizeModelTarget(rawLauncher)

    /**
     * R29-P2-15: Formats launcher selector pill labels without 180-char truncation and includes canonical
     * `launcher.name` whenever distinct from `launcher.title` so duplicate display titles stay distinguishable!
     */
    fun formatLauncherSelectorLabel(
        launcher: AgentLauncher,
        includeHealthWarning: Boolean = true,
    ): String {
        val safeTitle = sanitizeModelTarget(launcher.title)
        val safeName = sanitizeModelTarget(launcher.name)
        val base = when {
            safeTitle != null && safeName != null && safeTitle != safeName ->
                "$safeTitle · $safeName"
            safeTitle != null -> safeTitle
            safeName != null -> safeName
            else -> ""
        }
        return if (includeHealthWarning && launcher.health?.state in setOf("failing", "blocked")) {
            "$base (!)"
        } else {
            base
        }
    }

    /**
     * R29-P2-15: Formats explicit switch confirmation target without 180-char truncation, ALWAYS including
     * the canonical launcher name alongside any distinct display title so identical titles cannot masquerade.
     */
    fun formatPendingSwitchTarget(pending: SpatialPendingSwitch): String {
        val safeTitle = sanitizeModelTarget(pending.targetLauncherTitle)
        val safeName = sanitizeModelTarget(pending.targetPick.launcher)
        val launcherLabel = when {
            safeTitle != null && safeName != null && safeTitle != safeName ->
                "$safeTitle · $safeName"
            safeName != null -> safeName
            else -> safeTitle
        }
        return listOfNotNull(
            launcherLabel,
            sanitizeModelTarget(pending.targetPick.model),
            sanitizeModelTarget(pending.targetPick.effort),
        ).joinToString(" · ")
    }

    fun isExplicitSwitchError(error: Throwable): Boolean {
        if (error is AssistantRefused && error.code == "explicit_switch_required") return true
        val coded = hubCodedFailure(error)
        if (coded?.code == "explicit_switch_required") return true
        val raw = coded?.rawBody.orEmpty()
        return coded?.status == 409 && raw.contains("explicit_switch_required")
    }

    /**
     * R37-P2-22: Mirrors `server/internal/assistant/models/execution_lastgood.go:167` — a `LastGoodSpec` is restorable
     * ONLY when both `spec.runtime` and `spec.channel` are non-blank (legacy pre-spec entries return 404).
     */
    fun isRestorableLastGood(lastGood: persona.core.contracts.api.LastGoodSpec?): Boolean =
        lastGood != null &&
            !lastGood.spec.runtime.isNullOrBlank() &&
            !lastGood.spec.channel.isNullOrBlank()

    /**
     * R37-P2-22: Formats the Last Working Model card displaying live execution route (`runtime / channel`, matching
     * Go `proto.LastGoodSpec`), plus `model` and `effort`, falling back to legacy `launcher` only when route is absent.
     */
    fun formatLastGoodSummary(lastGood: persona.core.contracts.api.LastGoodSpec): String {
        val runtime = sanitizeModelTarget(lastGood.spec.runtime)
        val channel = sanitizeModelTarget(lastGood.spec.channel)
        val legacyLauncher = sanitizeModelTarget(lastGood.launcher)
        val routeLabel = listOfNotNull(runtime, channel)
            .joinToString(" / ")
            .takeIf(String::isNotEmpty)
            ?: legacyLauncher
        return listOfNotNull(
            routeLabel,
            sanitizeModelTarget(lastGood.spec.model),
            sanitizeModelTarget(lastGood.spec.effort),
        ).joinToString(" · ")
    }

    fun isRetryableSwitchError(error: Throwable): Boolean {
        if (error is SpatialUncertainSwitchReceiptException) return true
        if (error is HubFailure) {
            return error.retryable ||
                error.kind in setOf(
                    HubError.NoNetwork,
                    HubError.Unreachable,
                    HubError.ConnectionRefused,
                    HubError.Timeout,
                    HubError.Transport,
                ) ||
                (error.status != null && error.status!! >= 500)
        }
        val coded = hubCodedFailure(error)
        if (coded != null) {
            return coded.status == null || coded.status!! >= 500
        }
        return error is java.io.IOException
    }

    fun classifyError(error: Throwable): Pair<SpatialAssistantModelsErrorKind, String?> {
        if (isExplicitSwitchError(error)) {
            return SpatialAssistantModelsErrorKind.ExplicitSwitchRequired to sanitizeDetail(error.message)
        }
        return when (error) {
            is ModelRolesUnavailable -> SpatialAssistantModelsErrorKind.RolesUnavailable to null
            is AssistantRefused -> SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(error.message)
            is UnsupportedOperationException -> SpatialAssistantModelsErrorKind.NotSupported to null
            is HubFailure -> classifyHubFailure(error)
            else -> {
                val coded = hubCodedFailure(error)
                if (coded != null) classifyCodedFailure(coded, error.message)
                else SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(error.message)
            }
        }
    }

    private fun classifyHubFailure(failure: HubFailure): Pair<SpatialAssistantModelsErrorKind, String?> = when {
        failure.kind in setOf(
            HubError.NoNetwork,
            HubError.Unreachable,
            HubError.ConnectionRefused,
            HubError.Timeout,
            HubError.Transport,
        ) -> SpatialAssistantModelsErrorKind.Offline to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 403 ->
            SpatialAssistantModelsErrorKind.Forbidden to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 409 ->
            SpatialAssistantModelsErrorKind.Conflict to sanitizeDetail(failure.detail ?: failure.message)
        // P2-6: Preserve coded 404 `no_manager` as Failed instead of NotSupported / ReadinessUnavailable!
        failure.status == 404 && failure.code.equals("no_manager", ignoreCase = true) ->
            SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(failure.detail ?: failure.message)
        failure.status == 404 || failure.status == 405 || failure.status == 501 ->
            SpatialAssistantModelsErrorKind.NotSupported to null
        failure.status == 400 ->
            SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(failure.detail ?: failure.message)
        else ->
            SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(failure.detail ?: failure.message)
    }

    private fun classifyCodedFailure(coded: HubCodedFailure, message: String?): Pair<SpatialAssistantModelsErrorKind, String?> =
        when {
            coded.status == 403 -> SpatialAssistantModelsErrorKind.Forbidden to sanitizeDetail(message)
            coded.status == 409 -> SpatialAssistantModelsErrorKind.Conflict to sanitizeDetail(message)
            coded.status == 404 && (
                coded.code.equals("no_manager", ignoreCase = true) ||
                    message.orEmpty().contains("no_manager", ignoreCase = true)
                ) -> SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(message)
            coded.status == 404 || coded.status == 405 || coded.status == 501 ->
                SpatialAssistantModelsErrorKind.NotSupported to null
            coded.status == 400 -> SpatialAssistantModelsErrorKind.Refused to sanitizeDetail(message)
            else -> SpatialAssistantModelsErrorKind.Failed to sanitizeDetail(message)
        }

    /** Localized demo copy supplied from Android resources (keeps source code 100% English). */
    data class DemoCopy(
        val unavailableReason: String = "Launcher not allowed for assistant chats on this computer",
        val superviseName: String = "Supervision",
        val superviseDesc: String = "Automated follow-ups and background supervision",
        val writeName: String = "Primary Builder",
        val writeDesc: String = "Architecture design and end-to-end implementation",
        val reviewName: String = "Read-only Auditor",
        val reviewDesc: String = "Independent code review and contract verification",
        val stepComputerTitle: String = "Assistant computer online",
        val stepComputerDetail: String = "Mac Studio connected cleanly (18 ms)",
        val stepLauncherTitle: String = "Launcher ready",
        val stepModelTitle: String = "Model credentials valid",
        val stepFirstChatTitle: String = "Main chat ready",
    )

    /** Realistic localized Demo fixture for Wave 43 (Model Picker, Model Roles & Readiness). */
    fun demoInitialState(
        hubGeneration: Long,
        activeSession: Session?,
        copy: DemoCopy = DemoCopy(),
        isMainSession: Boolean = true,
    ): SpatialAssistantModelsState {
        val machineId = activeSession?.machineId?.takeIf(String::isNotBlank) ?: "studio-mac"
        val launchers = AssistantLaunchers(
            launchers = listOf(
                AgentLauncher(
                    name = "claude",
                    displayName = "Claude Code",
                    agentType = "claude",
                    model = "claude-opus-4-6",
                    assistant = true,
                    supervisionPolicy = true,
                    source = "path",
                    health = LauncherHealth(state = "working"),
                ),
                AgentLauncher(
                    name = "codex",
                    displayName = "Codex CLI",
                    agentType = "codex",
                    model = "gpt-5.4",
                    assistant = true,
                    supervisionPolicy = true,
                    source = "path",
                    health = LauncherHealth(state = "working"),
                ),
            ),
            default = LauncherDefault(
                provider = "claude",
                model = "claude-opus-4-6",
                effort = "high",
            ),
            unavailable = listOf(
                UnavailableLauncher(
                    name = "cursor-agent",
                    displayName = "Cursor Agent",
                    kind = "launcher",
                    agent = "cursor",
                    code = "launcher_out_of_scope",
                    reason = copy.unavailableReason,
                ),
            ),
        )
        val claudeModels = demoLauncherModels("claude")
        val rolesView = ModelRolesView(
            revision = 4L,
            defaultRole = "write",
            effectiveDefaultRole = "write",
            roles = mapOf(
                SUPERVISE_ROLE to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "claude",
                        model = "claude-sonnet-4-6",
                        effort = "medium",
                        displayName = copy.superviseName,
                        description = copy.superviseDesc,
                    ),
                    builtIn = true,
                    inherit = true,
                    roleKind = "system",
                    resolved = ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high"),
                ),
                "write" to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "claude",
                        model = "claude-opus-4-6",
                        effort = "high",
                        displayName = copy.writeName,
                        description = copy.writeDesc,
                        delegationMode = "always",
                    ),
                    roleKind = "worker",
                    resolved = ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high"),
                ),
                "review" to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "codex",
                        model = "gpt-5.4",
                        effort = "high",
                        displayName = copy.reviewName,
                        description = copy.reviewDesc,
                        readonly = true,
                        permissionMode = "plan",
                    ),
                    roleKind = "worker",
                    resolved = ResolvedBinding(provider = "codex", model = "gpt-5.4", effort = "high"),
                ),
            ),
        )
        val readiness = AssistantReadiness(
            mode = AssistantReadiness.FULL,
            ready = true,
            machine = ReadinessMachine(id = machineId, name = "Mac Studio"),
            launcher = "claude",
            steps = listOf(
                ReadinessStep(
                    id = ReadinessStep.COMPUTER,
                    state = ReadinessStep.OK,
                    machine = "Mac Studio",
                    title = copy.stepComputerTitle,
                    detail = copy.stepComputerDetail,
                ),
                ReadinessStep(
                    id = ReadinessStep.CLAUDE,
                    state = ReadinessStep.OK,
                    launcher = "claude",
                    version = "2.1.14",
                    title = copy.stepLauncherTitle,
                    detail = "Claude Code v2.1.14",
                ),
                ReadinessStep(
                    id = ReadinessStep.MODEL,
                    state = ReadinessStep.OK,
                    title = copy.stepModelTitle,
                    detail = "claude-opus-4-6 · high",
                ),
                ReadinessStep(
                    id = ReadinessStep.FIRST_MESSAGE,
                    state = ReadinessStep.OK,
                    title = copy.stepFirstChatTitle,
                ),
            ),
            probe = ReadinessProbe(
                ok = true,
                agent = "claude",
                model = "claude-opus-4-6",
                answer = "ok",
                millis = 640L,
            ),
            dismissed = false,
            checkedAt = "2026-12-21T00:00:00Z",
        )
        val lastGood = persona.core.contracts.api.LastGoodSpec(
            spec = persona.core.contracts.api.ExecutionSpec(
                runtime = "claude",
                channel = "anthropic",
                model = "claude-sonnet-4-6",
                effort = "medium",
            ),
            launcher = "claude",
            machine = machineId,
            at = "2026-12-20T22:15:00Z",
        )
        val normMgr = normalizeManager(activeSession?.manager)
        return SpatialAssistantModelsState(
            hubGeneration = hubGeneration,
            loadedManager = normMgr,
            loadedPinnedManager = normMgr,
            loadedSessionKey = activeSession?.key,
            loadedMachineId = machineId,
            loadedIsMainSession = isMainSession,
            loaded = true,
            launcherList = launchers,
            selectedLauncherName = activeSession?.modelPick?.launcher?.takeIf(String::isNotBlank)
                ?: activeSession?.launcher?.takeIf(String::isNotBlank)
                ?: "claude",
            selectedLauncherModels = claudeModels,
            lastGood = lastGood,
            rolesView = rolesView,
            rolesSupported = true,
            readiness = readiness,
            readinessSupported = true,
        )
    }

    fun demoLauncherModels(launcher: String): LauncherModels = when (launcher.lowercase()) {
        "codex" -> LauncherModels(
            agent = "codex",
            supportsStartModel = true,
            effortRule = "listed",
            modelPolicy = "passthrough",
            models = listOf(
                AgentModel(
                    id = "gpt-5.4",
                    name = "GPT-5.4",
                    isDefault = true,
                    efforts = listOf("low", "medium", "high", "xhigh"),
                    defaultEffort = "high",
                ),
                AgentModel(
                    id = "gpt-5.4-mini",
                    name = "GPT-5.4 Mini",
                    efforts = listOf("low", "medium", "high"),
                    defaultEffort = "medium",
                ),
            ),
        )
        else -> LauncherModels(
            agent = "claude",
            supportsStartModel = true,
            effortRule = "listed",
            modelPolicy = "passthrough",
            models = listOf(
                AgentModel(
                    id = "claude-opus-4-6",
                    name = "Claude Opus 4.6",
                    isDefault = true,
                    efforts = listOf("low", "medium", "high", "max"),
                    defaultEffort = "high",
                ),
                AgentModel(
                    id = "claude-sonnet-4-6",
                    name = "Claude Sonnet 4.6",
                    efforts = listOf("low", "medium", "high"),
                    defaultEffort = "medium",
                ),
                AgentModel(
                    id = "claude-haiku-4-5",
                    name = "Claude Haiku 4.5",
                    efforts = listOf("low", "medium"),
                    defaultEffort = "low",
                ),
            ),
        )
    }
}
