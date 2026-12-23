package persona.spacepro.state

import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherQuota
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.QuotaPool
import persona.core.contracts.api.QuotaUsage
import persona.core.contracts.api.QuotaWindow
import persona.core.domain.ShareRedact
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.util.Locale
import kotlin.math.roundToInt

/** Notice kinds published by Wave 45 Native Machine Management actions. */
enum class SpatialMachineNoticeKind {
    Reconnecting,
    Reconnected,
    DeployStarted,
    DeployCompleted,
    Renamed,
    RemovalRequested,
    Removed,
    RemovedRestartRequired,
    HerdrStarted,
    QuotasRefreshed,
}

/** Classified error kinds for Wave 45 Native Machine Management actions. */
enum class SpatialMachineErrorKind {
    InvalidName,
    Forbidden,
    NotFound,
    DefaultMachine,
    LinkSwitchInProgress,
    Offline,
    Unsupported,
    Failed,
}

/** Action domain that produced a [SpatialMachineFeedback] banner, preventing cross-action bookkeeping cleanup. */
enum class SpatialMachineFeedbackOwner {
    None,
    Reconnect,
    Deploy,
    Rename,
    Remove,
    Herdr,
}

/** User-visible status or error feedback for a machine or global machine management action. */
data class SpatialMachineFeedback(
    val noticeKind: SpatialMachineNoticeKind? = null,
    val errorKind: SpatialMachineErrorKind? = null,
    val detail: String? = null,
    val isError: Boolean = errorKind != null,
    val owner: SpatialMachineFeedbackOwner = SpatialMachineFeedbackOwner.None,
    val token: Long = 0L,
)

/** Active inline rename draft bound to a single machine, normalized manager owner, and monotonic token. */
data class SpatialMachineRenameDraft(
    val machineId: String,
    val draftName: String,
    val managerOwner: String? = null,
    val draftToken: Long = 0L,
    val saving: Boolean = false,
    val errorKind: SpatialMachineErrorKind? = null,
    val errorDetail: String? = null,
)

/** Active 2-step remove confirmation bound to a single machine, its normalized manager owner, socket generation, and monotonic token. */
data class SpatialMachineRemovePrompt(
    val machineId: String,
    val displayName: String,
    val managerOwner: String? = null,
    val confirmToken: Long,
    val socketGeneration: Long? = null,
    val removing: Boolean = false,
    val errorKind: SpatialMachineErrorKind? = null,
    val errorDetail: String? = null,
)

/** Per-launcher on-demand quota inspection state, bound to the actual responding computer identity when attributed. */
data class SpatialLauncherQuotaState(
    val loading: Boolean = false,
    val answer: LauncherQuotaAnswer? = null,
    val responderMachineId: String? = null,
    val responderManagerOwner: String? = null,
    val responderTracked: Boolean = false,
    val error: String? = null,
    val failed: Boolean = false,
)

/** Per-machine management, Herdr runtime, launcher roster, and quota state. */
data class SpatialMachineDetailManagementState(
    val herdr: HerdrState? = null,
    val herdrLoading: Boolean = false,
    val herdrStarting: Boolean = false,
    val herdrUnsupported: Boolean = false,
    val herdrError: String? = null,
    val herdrFailed: Boolean = false,
    val launchers: List<AgentLauncher> = emptyList(),
    val launchersLoaded: Boolean = false,
    val launchersLoading: Boolean = false,
    val launchersError: String? = null,
    val launchersFailed: Boolean = false,
    val quotaByLauncher: Map<String, SpatialLauncherQuotaState> = emptyMap(),
    val runtimeReloadGen: Long = 0L,
    val reconnecting: Boolean = false,
    val reconnectObservedOffline: Boolean = false,
    val reconnectDispatchRosterSeq: Long = 0L,
    val deploying: Boolean = false,
    val deployObservedActive: Boolean = false,
    val deployObservedCompleted: Boolean = false,
    val deployAmbiguousFailure: Boolean = false,
    val deployBaselineError: String? = null,
    val removing: Boolean = false,
    val restartRequired: Boolean = false,
    val observedManagerOwner: String? = null,
    val ownerTracked: Boolean = false,
    val observedOnline: Boolean? = null,
    val feedback: SpatialMachineFeedback? = null,
    val feedbackByOwner: Map<SpatialMachineFeedbackOwner, SpatialMachineFeedback> = emptyMap(),
) {
    /**
     * Normalized owner-keyed feedback map, preserving backward compatibility with state snapshots
     * that populate [feedback] directly without explicitly seeding [feedbackByOwner].
     */
    fun normalizedFeedbackByOwner(): Map<SpatialMachineFeedbackOwner, SpatialMachineFeedback> =
        if (feedbackByOwner.isNotEmpty()) {
            feedbackByOwner
        } else if (feedback != null) {
            mapOf(feedback.owner to feedback)
        } else {
            emptyMap()
        }

    /** Updates the independent feedback slot for [owner] and recomputes the arbitrated primary [feedback]. */
    fun withOwnerFeedback(
        owner: SpatialMachineFeedbackOwner,
        next: SpatialMachineFeedback?,
    ): SpatialMachineDetailManagementState {
        val base = normalizedFeedbackByOwner()
        val updated = if (next == null) base - owner else base + (owner to next)
        return copy(
            feedback = SpatialMachineManagementModel.selectPrimaryFeedback(updated),
            feedbackByOwner = updated,
        )
    }

    /** Removes all feedback slots for [owners] and recomputes the arbitrated primary [feedback]. */
    fun withoutFeedbackOwners(
        owners: Set<SpatialMachineFeedbackOwner>,
    ): SpatialMachineDetailManagementState {
        if (owners.isEmpty()) return this
        val base = normalizedFeedbackByOwner()
        val updated = base - owners
        return copy(
            feedback = SpatialMachineManagementModel.selectPrimaryFeedback(updated),
            feedbackByOwner = updated,
        )
    }
}

/** Hub-wide gateway quota summary state (`GET /api/v1/launchers/quotas`). */
data class SpatialGatewayQuotasState(
    val expanded: Boolean = false,
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val unsupported: Boolean = false,
    val gateways: List<LauncherQuotaAnswer> = emptyList(),
    val error: String? = null,
    val failed: Boolean = false,
)

/** Localized strings bundle for Demo machine management fixtures (English defaults for pure JVM tests). */
data class SpatialMachineDemoStrings(
    val outdatedHint: String = "Update recommended for full tool streaming",
    val usageToday: String = "Today",
    val windowFiveHour: String = "5-hour window",
    val windowMonthlyBudget: String = "Monthly budget",
    val windowWeeklyQuota: String = "Weekly quota",
    val poolHealthyDetail: String = "Healthy capacity",
)

/** Root Wave 45 Native Machine Management slice stored in [SpatialUiState]. */
data class SpatialMachineManagementState(
    val hubGeneration: Long = 0L,
    val liveRemovalAuthorized: Boolean = false,
    val byMachine: Map<String, SpatialMachineDetailManagementState> = emptyMap(),
    val renameDraft: SpatialMachineRenameDraft? = null,
    val removePrompt: SpatialMachineRemovePrompt? = null,
    val gatewayQuotas: SpatialGatewayQuotasState = SpatialGatewayQuotasState(),
    val globalFeedback: SpatialMachineFeedback? = null,
) {
    fun forMachine(machineId: String): SpatialMachineDetailManagementState =
        byMachine[machineId] ?: SpatialMachineDetailManagementState()
}

/** Normalized health severity bucket for an [AgentLauncher]'s [LauncherHealth]. */
enum class SpatialLauncherHealthCategory {
    Ok,
    Warning,
    Error,
    Unknown,
}

/** Normalized launcher discovery source category for localized display. */
enum class SpatialLauncherSourceKind {
    Managed,
    Path,
    ShellProfile,
    Config,
    Other,
}

/** Known wire deploy stages from [Machine.deployPhase]. */
enum class SpatialDeployPhase {
    WaitingIdle,
    Draining,
    Transferring,
    Restarting,
    Confirming,
    Unknown,
}

/** Result of validating a user-entered computer name before calling `PUT /api/v1/machines/{id}/name`. */
sealed interface SpatialMachineRenameValidation {
    data class Valid(val normalizedName: String) : SpatialMachineRenameValidation
    data object Invalid : SpatialMachineRenameValidation
}

/**
 * Pure Kotlin domain helpers, feature gates, validation, error classification, quota formatting,
 * and Demo fixtures for Wave 45 Native Machine Management.
 */
object SpatialMachineManagementModel {
    const val FEATURE_MACHINE_RENAME = "machine_rename"
    const val FEATURE_MACHINE_REMOVE = "machine_remove"
    const val MAX_MACHINE_NAME_LENGTH = 40
    const val MAX_ERROR_DETAIL_CHARS = 180
    const val GATEWAY_QUOTAS_LIST_KEY = "infra:gateway_quotas"
    const val MACHINES_EMPTY_LIST_KEY = "infra:machines_empty"
    const val UNSPECIFIED_MANAGER_OWNER = "\u0000unspecified-manager-owner\u0000"

    fun machineCardListKey(machineId: String): String = "machine:$machineId"

    private val redactOptions = ShareRedact.Options(preservePairingLinks = false)
    private val urlUserinfoPattern = Regex(
        """(?i)\b([a-z][a-z0-9+.\-]*://)[^/\s@]+@""",
    )
    // Fail-closed from any credential-bearing header, sensitive key-value/JSON field (including
    // compound snake/kebab/dot/camel identifiers and computer-link signatures), or auth scheme to end of string (DOT_MATCHES_ALL).
    private val cookieHeaderPattern = Regex(
        """(?is)(?:\\?["']|(?<![a-z0-9_.\-]))[a-z0-9_.\-]*cookies?[a-z0-9_.\-]*(?:\\?["'])?\s*[:=].*$""",
    )
    private val authHeaderPattern = Regex(
        """(?is)(?:\\?["']|(?<![a-z0-9_.\-]))[a-z0-9_.\-]*authorization[a-z0-9_.\-]*(?:\\?["'])?\s*[:=].*$""",
    )
    private val kvSecretPattern = Regex(
        """(?is)(?:\\?["']|(?<![a-z0-9_.\-]))[a-z0-9_.\-]*(?:tokens?|secrets?|passwords?|passwd|pwd|passphrases?|credentials?|apikeys?|api[_.\-]?keys?|access[_.\-]?keys?|private[_.\-]?keys?|signing[_.\-]?keys?|master[_.\-]?keys?|client[_.\-]?keys?|secret[_.\-]?keys?|encryption[_.\-]?keys?|session[_.\-]?ids?|auth[_.\-]?keys?|auth[_.\-]?headers?|jwts?)[a-z0-9_.\-]*(?:\\?["'])?\s*[:=].*$""",
    )
    private val sigKvPattern = Regex(
        """(?is)(?:\\?["']|(?<![a-z0-9_.\-]))(?:[a-z0-9_.\-]*[_.\-])?(?:sig|signatures?)(?:[_.\-][a-z0-9_.\-]*)?(?:\\?["'])?\s*[:=].*$""",
    )
    private val schemeSecretPattern = Regex(
        """(?is)\b(?:bearer|basic|digest|negotiate|aws4-hmac-sha256)\s+.*$""",
    )
    private val prefixedKeyPattern = Regex(
        """(?i)\b(?:sk-[a-z0-9_\-]{6,}|github_pat_[a-z0-9_]{12,}|gh[pousr]_[a-z0-9]{10,}|pk_[a-z0-9_\-]{8,}|xox[baprs]-[a-z0-9\-]{8,}|akia[0-9a-z]{16})""",
    )
    private val privateIpPattern = Regex(
        """\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b""",
    )
    private val unicodeEscapePattern = Regex("""\\u([0-9a-fA-F]{4})""")
    private val lineSplitPattern = Regex("""\r\n|[\r\n\u0085\u2028\u2029]""")

    fun isManagementAvailable(workspaceMode: WorkspaceMode): Boolean = when (workspaceMode) {
        WorkspaceMode.Demo -> true
        WorkspaceMode.Unpaired -> false
        is WorkspaceMode.Live -> workspaceMode.connectionState != ConnectionState.Revoked
    }

    fun isLiveDestructiveOnline(workspaceMode: WorkspaceMode): Boolean = when (workspaceMode) {
        WorkspaceMode.Demo -> true
        WorkspaceMode.Unpaired -> false
        is WorkspaceMode.Live -> workspaceMode.connectionState == ConnectionState.Online
    }

    fun canRename(isDemo: Boolean, hubFeatures: Set<String>): Boolean =
        isDemo || FEATURE_MACHINE_RENAME in hubFeatures

    fun canRemove(isDemo: Boolean, hubFeatures: Set<String>): Boolean =
        isDemo || FEATURE_MACHINE_REMOVE in hubFeatures

    fun normalizeManagerOwner(raw: String?): String? =
        raw?.trim()?.takeIf(String::isNotEmpty)

    /**
     * Deterministic arbitration across concurrent action feedback slots:
     * 1. Active errors (`isError == true`) always outrank non-error notices so an independent notice
     *    cannot silently hide an unseen failure before the user sees or dismisses it.
     * 2. Within the same priority tier, the highest monotonic [SpatialMachineFeedback.token] wins.
     */
    fun selectPrimaryFeedback(
        byOwner: Map<SpatialMachineFeedbackOwner, SpatialMachineFeedback>,
    ): SpatialMachineFeedback? {
        if (byOwner.isEmpty()) return null
        var best: SpatialMachineFeedback? = null
        for (fb in byOwner.values) {
            val cur = best
            if (cur == null ||
                (fb.isError && !cur.isError) ||
                (fb.isError == cur.isError && fb.token > cur.token)
            ) {
                best = fb
            }
        }
        return best
    }

    /**
     * Validates a computer rename input per `docs/protocol/protocol.md` ("Renaming a computer"):
     * - Empty / whitespace-only string is valid and resets the computer's display name back to its ID.
     * - Otherwise must be single-line, contain no ISO control characters, and be at most 40 Unicode code points.
     */
    fun validateRenameInput(raw: String): SpatialMachineRenameValidation {
        if (raw.any { isDisallowedLineBreak(it) }) return SpatialMachineRenameValidation.Invalid
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return SpatialMachineRenameValidation.Valid("")
        if (trimmed.any { it.isISOControl() || isDisallowedLineBreak(it) }) return SpatialMachineRenameValidation.Invalid
        if (trimmed.codePointCount(0, trimmed.length) > MAX_MACHINE_NAME_LENGTH) {
            return SpatialMachineRenameValidation.Invalid
        }
        return SpatialMachineRenameValidation.Valid(trimmed)
    }

    private fun isDisallowedLineBreak(ch: Char): Boolean =
        ch == '\n' || ch == '\r' || ch == '\u0085' || ch == '\u2028' || ch == '\u2029' ||
            Character.getType(ch).let { it == Character.LINE_SEPARATOR.toInt() || it == Character.PARAGRAPH_SEPARATOR.toInt() }

    fun codePointLength(text: String): Int =
        text.trim().let { if (it.isEmpty()) 0 else it.codePointCount(0, it.length) }

    fun canTriggerDeploy(machine: Machine, localDeploying: Boolean): Boolean =
        !machine.deploying && !localDeploying && machine.canDeploy != false

    fun deployPhaseOf(raw: String?): SpatialDeployPhase = when (raw?.trim()?.lowercase(Locale.ROOT)) {
        "waiting_idle" -> SpatialDeployPhase.WaitingIdle
        "draining" -> SpatialDeployPhase.Draining
        "transferring" -> SpatialDeployPhase.Transferring
        "restarting" -> SpatialDeployPhase.Restarting
        "confirming" -> SpatialDeployPhase.Confirming
        else -> SpatialDeployPhase.Unknown
    }

    fun launcherHealthCategory(health: LauncherHealth?): SpatialLauncherHealthCategory {
        val st = health?.state?.trim()?.lowercase(Locale.ROOT).orEmpty()
        return when (st) {
            "ok", "ready", "healthy", "working" -> SpatialLauncherHealthCategory.Ok
            "degraded", "repairing", "cooldown", "partial" -> SpatialLauncherHealthCategory.Warning
            "blocked", "error", "failed", "failing", "unhealthy", "exhausted" -> SpatialLauncherHealthCategory.Error
            else -> SpatialLauncherHealthCategory.Unknown
        }
    }

    fun launcherSourceKind(rawSource: String?): SpatialLauncherSourceKind? {
        val st = rawSource?.trim()?.lowercase(Locale.ROOT).orEmpty()
        if (st.isEmpty()) return null
        return when (st) {
            "managed", "builtin", "bundled" -> SpatialLauncherSourceKind.Managed
            "path", "system", "env" -> SpatialLauncherSourceKind.Path
            "zshrc", "bashrc", "profile", "shell", "fish", "zprofile", "bash_profile" -> SpatialLauncherSourceKind.ShellProfile
            "config", "configured", "manual", "custom" -> SpatialLauncherSourceKind.Config
            else -> SpatialLauncherSourceKind.Other
        }
    }

    fun quotaRatio(window: QuotaWindow): Float? {
        val ratio = window.usedRatio?.takeIf(Double::isFinite)
            ?: run {
                val used = window.used?.takeIf(Double::isFinite)
                val limit = window.limit?.takeIf { it.isFinite() && it > 0.0 }
                if (used != null && limit != null) used / limit else null
            }
        return ratio?.coerceIn(0.0, 1.0)?.toFloat()
    }

    fun formatQuotaWindowAmount(window: QuotaWindow, requestsSuffix: String = "req"): String? {
        val used = window.used?.takeIf(Double::isFinite)
        val limit = window.limit?.takeIf { it.isFinite() && it > 0.0 }
        val unit = window.unit?.trim()?.lowercase(Locale.ROOT).orEmpty()
        if (used != null && limit != null) {
            return when (unit) {
                "usd" -> String.format(Locale.US, "$%.2f / $%.2f", used, limit)
                "percent" -> "${used.roundToInt().coerceIn(0, 100)}% / ${limit.roundToInt()}%"
                "tokens" -> "${formatCompactCount(used.toLong())} / ${formatCompactCount(limit.toLong())}"
                "requests" -> "${formatCompactCount(used.toLong())} / ${formatCompactCount(limit.toLong())} $requestsSuffix"
                "credits" -> String.format(Locale.US, "%.1f / %.1f", used, limit)
                else -> "${formatCompactNumber(used)} / ${formatCompactNumber(limit)}"
            }
        }
        val ratio = window.usedRatio?.takeIf(Double::isFinite) ?: return null
        return "${(ratio.coerceIn(0.0, 1.0) * 100.0).roundToInt()}%"
    }

    fun formatCompactCount(count: Long): String {
        val abs = kotlin.math.abs(count)
        return when {
            abs >= 1_000_000_000L -> String.format(Locale.US, "%.1fB", count / 1_000_000_000.0)
            abs >= 1_000_000L -> String.format(Locale.US, "%.1fM", count / 1_000_000.0)
            abs >= 1_000L -> String.format(Locale.US, "%.1fK", count / 1_000.0)
            else -> count.toString()
        }
    }

    private fun formatCompactNumber(value: Double): String {
        val rounded = value.roundToInt().toDouble()
        return if (kotlin.math.abs(value - rounded) < 0.005) {
            formatCompactCount(value.toLong())
        } else {
            String.format(Locale.US, "%.1f", value)
        }
    }

    fun isUnsupportedRoute(error: Throwable): Boolean {
        if (error is UnsupportedOperationException) return true
        val hf = error as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }

    fun classifyFailure(error: Throwable, treat404AsNotFound: Boolean = true): Pair<SpatialMachineErrorKind, String?> {
        if (error is UnsupportedOperationException) {
            return SpatialMachineErrorKind.Unsupported to null
        }
        val hf = error as? HubFailure
        if (hf != null) {
            val code = hf.code?.trim()?.lowercase(Locale.ROOT).orEmpty()
            val rawDetail = hf.userMessage?.takeIf(String::isNotBlank)
                ?: hf.detail?.takeIf(String::isNotBlank)
                ?: hf.message.takeUnless { it == hf.kind.name }
            val detail = redactErrorText(rawDetail)
            val kind = when {
                hf.kind == HubError.NoNetwork ||
                    hf.kind == HubError.Timeout ||
                    hf.kind == HubError.Unreachable ||
                    hf.kind == HubError.ConnectionRefused -> SpatialMachineErrorKind.Offline
                hf.status == 403 || code == "forbidden" -> SpatialMachineErrorKind.Forbidden
                hf.status == 400 && code == "invalid_name" -> SpatialMachineErrorKind.InvalidName
                hf.status == 409 && code == "default_machine" -> SpatialMachineErrorKind.DefaultMachine
                hf.status == 409 && code == "link_switch_in_progress" -> SpatialMachineErrorKind.LinkSwitchInProgress
                hf.status == 405 || hf.status == 501 -> SpatialMachineErrorKind.Unsupported
                hf.status == 404 -> if (treat404AsNotFound) SpatialMachineErrorKind.NotFound else SpatialMachineErrorKind.Unsupported
                hf.status == 503 && (code == "assistant_offline" || code == "member_unreachable") -> SpatialMachineErrorKind.Offline
                else -> SpatialMachineErrorKind.Failed
            }
            return kind to detail
        }
        return SpatialMachineErrorKind.Failed to redactErrorText(error.message)
    }

    private fun normalizeDiagnosticEscapes(text: String): String {
        val unescapedUnicode = unicodeEscapePattern.replace(text) { m ->
            val code = m.groupValues[1].toInt(16)
            val ch = code.toChar()
            if (code < 0x20 || ch.isISOControl() || isDisallowedLineBreak(ch)) " " else ch.toString()
        }
        val slashNormalized = unescapedUnicode.replace("\\/", "/")
        val sb = StringBuilder(slashNormalized.length)
        for (ch in slashNormalized) {
            if (ch.isISOControl() || isDisallowedLineBreak(ch)) sb.append(' ') else sb.append(ch)
        }
        return sb.toString()
    }

    fun redactErrorText(raw: String?): String? {
        val firstLine = raw?.split(lineSplitPattern)?.firstOrNull { it.isNotBlank() }?.trim() ?: return null
        if (firstLine.isEmpty()) return null
        val normalized = normalizeDiagnosticEscapes(firstLine)
        val shareRedacted = ShareRedact.redactPlainText(
            ShareRedact.stripHubCredentialsInText(normalized, redactOptions),
            redactOptions,
        )
        val cleaned = shareRedacted
            .replace(urlUserinfoPattern, "$1[redacted]@")
            .replace(cookieHeaderPattern, "[redacted]")
            .replace(authHeaderPattern, "[redacted]")
            .replace(kvSecretPattern, "[redacted]")
            .replace(sigKvPattern, "[redacted]")
            .replace(schemeSecretPattern, "[redacted]")
            .replace(prefixedKeyPattern, "[redacted]")
            .replace(privateIpPattern, "[private-host]")
            .replace(Regex("""\s+"""), " ")
            .trim()
        if (cleaned.isEmpty()) return null
        return if (cleaned.length > MAX_ERROR_DETAIL_CHARS) {
            cleaned.take(MAX_ERROR_DETAIL_CHARS - 1) + "…"
        } else {
            cleaned
        }
    }

    /** Display-safe redaction for externally supplied quota metadata labels and identifiers. */
    fun redactQuotaLabel(raw: String?): String? = redactErrorText(raw)

    /** Display-safe redaction for an externally supplied [AgentLauncher]'s rendered title. */
    fun formatLauncherTitle(launcher: AgentLauncher): String =
        redactQuotaLabel(launcher.title)?.takeIf(String::isNotBlank)
            ?: redactQuotaLabel(launcher.name).orEmpty()

    /** Display-safe redaction for an externally supplied [AgentLauncher]'s model string. */
    fun formatLauncherModel(launcher: AgentLauncher): String? =
        redactQuotaLabel(launcher.model)?.takeIf(String::isNotBlank)

    /** Builds a credential-redacted quota card header from externally supplied gateway, key, and machine names. */
    fun formatQuotaHeader(answer: LauncherQuotaAnswer, fallbackMachineId: String? = null): String? {
        val quota = answer.quota ?: return null
        val rawGateway = quota.gatewayName?.takeIf(String::isNotBlank) ?: quota.gateway.takeIf(String::isNotBlank)
        return listOfNotNull(
            redactQuotaLabel(rawGateway),
            redactQuotaLabel(quota.keyName),
            redactQuotaLabel(answer.machine ?: fallbackMachineId),
        ).joinToString(" · ").takeIf(String::isNotEmpty)
    }

    // ---- Stateful Demo Mode Fixtures ----

    fun demoHerdr(machine: Machine): HerdrState = when {
        !machine.online -> HerdrState(autostart = true, running = false, known = false)
        machine.id.contains("linux", ignoreCase = true) || machine.os?.contains("linux", ignoreCase = true) == true ->
            HerdrState(autostart = false, running = false, known = true)
        else -> HerdrState(autostart = true, running = true, known = true)
    }

    fun demoLaunchers(
        machine: Machine,
        strings: SpatialMachineDemoStrings = SpatialMachineDemoStrings(),
    ): List<AgentLauncher> {
        val isSecondary = machine.id.contains("linux", ignoreCase = true) ||
            machine.os?.contains("linux", ignoreCase = true) == true
        return buildList {
            add(
                AgentLauncher(
                    name = "claude",
                    displayName = "Claude Code",
                    model = "claude-sonnet-4-6",
                    agentType = "claude",
                    assistant = !isSecondary,
                    source = "managed",
                    health = LauncherHealth(
                        state = if (machine.online) "ok" else "degraded",
                        kind = if (machine.online) null else "offline",
                    ),
                ),
            )
            add(
                AgentLauncher(
                    name = "codex",
                    displayName = "Codex CLI",
                    model = "gpt-5.4",
                    agentType = "codex",
                    source = "path",
                    health = LauncherHealth(
                        state = if (isSecondary) "degraded" else "ok",
                        kind = if (isSecondary) "cli_outdated" else null,
                        error = if (isSecondary) strings.outdatedHint else null,
                    ),
                ),
            )
            if (!isSecondary) {
                add(
                    AgentLauncher(
                        name = "gemini",
                        displayName = "Gemini CLI",
                        model = "gemini-2.5-pro",
                        agentType = "gemini",
                        source = "zshrc",
                        health = LauncherHealth(state = "ok"),
                    ),
                )
            }
        }
    }

    fun demoLauncherQuota(
        machineId: String,
        launcherName: String,
        strings: SpatialMachineDemoStrings = SpatialMachineDemoStrings(),
    ): LauncherQuotaAnswer = when (launcherName.lowercase(Locale.ROOT)) {
        "claude" -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            quota = LauncherQuota(
                gateway = "anthropic-direct",
                gatewayName = "Anthropic API",
                keyName = "studio-team-primary",
                usage = listOf(
                    QuotaUsage(label = strings.usageToday, requests = 148, tokens = 1_420_000, costUsd = 4.82),
                ),
                budget = listOf(
                    QuotaWindow(label = strings.windowFiveHour, usedRatio = 0.34, used = 34.0, limit = 100.0, unit = "percent"),
                    QuotaWindow(label = strings.windowMonthlyBudget, usedRatio = 0.42, used = 84.0, limit = 200.0, unit = "usd"),
                ),
                pools = listOf(
                    QuotaPool(name = "Claude Pro Max", state = "available", detail = strings.poolHealthyDetail),
                ),
            ),
        )
        "codex" -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            quota = LauncherQuota(
                gateway = "openai-codex",
                gatewayName = "OpenAI Gateway",
                keyName = "codex-workspace",
                usage = listOf(
                    QuotaUsage(label = strings.usageToday, requests = 64, tokens = 580_000, costUsd = 2.15),
                ),
                budget = listOf(
                    QuotaWindow(label = strings.windowWeeklyQuota, usedRatio = 0.61, used = 61.0, limit = 100.0, unit = "percent"),
                ),
                pools = listOf(
                    QuotaPool(name = "Codex Plus", state = "ok"),
                ),
            ),
        )
        else -> LauncherQuotaAnswer(
            machine = machineId,
            checkedAt = "2026-12-23T17:00:00Z",
            unsupported = true,
        )
    }

    fun demoGatewayQuotas(
        machines: List<Machine>,
        strings: SpatialMachineDemoStrings = SpatialMachineDemoStrings(),
    ): List<LauncherQuotaAnswer> {
        val primaryId = machines.firstOrNull()?.id ?: "mac-studio"
        return listOf(
            demoLauncherQuota(primaryId, "claude", strings),
            demoLauncherQuota(primaryId, "codex", strings),
        )
    }
}
