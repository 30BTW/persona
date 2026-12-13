package persona.core.contracts.api

import persona.core.contracts.CoreTextException
import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import persona.core.contracts.generated.HubUpgradePhase
import persona.core.contracts.generated.HubUpgradeRisk
import persona.core.contracts.generated.HubUpgradeStatus

/**
 * Settings › Hub version (docs/operations/hub-update.md "In the app"): the selected hub's version and channel, checking for and installing a
 * release, what an update waits for, auto-update and the history. The same API the web's `lib/hub-update.ts` and
 * iOS's `HubUpdate.swift` use. Bound to the active pairing's selected hub.
 */
interface HubUpdates {
    /** The hub's `hub_update` pushes: the status after every change, while the page is open too. */
    val events: Flow<HubUpdateStatus> get() = emptyFlow()

    /** `GET /api/v1/hub/update`; a hub from before updates in the app is a [HubUpdatesUnsupported]. */
    suspend fun status(): HubUpdateStatus

    /** `POST /api/v1/hub/update/check`. */
    suspend fun check(): HubUpdateStatus

    /** `POST /api/v1/hub/update/check` with optional read-only [preview] (skips auto-install on the hub). */
    suspend fun check(preview: Boolean): HubUpdateStatus = check()

    /** `POST /api/v1/hub/update`: [now] skips waiting for the assistant and the agents to be idle. */
    suspend fun start(now: Boolean): HubUpdateStatus

    /**
     * `POST /api/v1/hub/update` with an optional scoped [confirmClientCompat] token returned by a prior 409 conflict
     * when the candidate would disconnect incompatible apps.
     */
    suspend fun start(now: Boolean, confirmClientCompat: String?): HubUpdateStatus = start(now)

    /** `PUT /api/v1/hub/update/settings` with only the values given. */
    suspend fun settings(auto: Boolean? = null, noticeSeen: Boolean? = null): HubUpdateStatus

    /** `PUT /api/v1/hub/update/settings` with optional [hideUpdateNotice]. */
    suspend fun settings(auto: Boolean? = null, noticeSeen: Boolean? = null, hideUpdateNotice: Boolean?): HubUpdateStatus =
        settings(auto, noticeSeen)

    /** `PUT /api/v1/hub/update/settings` with optional [source] (`release` | `beta` | `web-dev`). */
    suspend fun settings(
        auto: Boolean? = null,
        noticeSeen: Boolean? = null,
        hideUpdateNotice: Boolean? = null,
        source: String?,
    ): HubUpdateStatus = if (source != null) throw HubUpdateActionUnsupportedException() else settings(auto, noticeSeen, hideUpdateNotice)

    /** `POST /api/v1/hub/update/cancel`: requests cancellation of an interruptible update in progress. */
    suspend fun cancel(): HubUpdateStatus = throw HubUpdateActionUnsupportedException()

    /** `GET /api/v1/hub/update/history`, newest first. */
    suspend fun history(): List<HubUpdateRecord>
}

/** The hub has no `/api/v1/hub/update` (404): it predates updates in the app. */
class HubUpdatesUnsupported : CoreTextException(CoreText.of(Key.HubUpdatesUnsupported))

/** The hub does not support a newer hub-update control endpoint (404 / 405 / 501). */
class HubUpdateActionUnsupportedException : UnsupportedOperationException("Hub update action unavailable")

/** HTTP 409 from `POST /api/v1/hub/update` carrying an updated [HubUpdateStatus] (client warning or hard block). */
class HubUpdateConflictException(val status: HubUpdateStatus) :
    CoreTextException(CoreText.plain(status.error?.takeIf { it.isNotBlank() } ?: "Hub update conflict"))

/** GET /api/v1/hub/update and the `hub_update` event's `update`. */
@Serializable
data class HubUpdateStatus(
    val version: String = "",
    val build: Long = 0,
    /** release | beta | docker | dev */
    val channel: String = "dev",
    @SerialName("can_update") val canUpdate: Boolean = false,
    @SerialName("can_cancel") val canCancel: Boolean = false,
    val cancelling: Boolean = false,
    @SerialName("supports_preview") val supportsPreview: Boolean = false,
    @SerialName("why_not") val whyNot: String? = null,
    val latest: HubRelease? = null,
    /** idle | checking | available | resolving | building | applying_backup | backing_up | downloading | waiting_idle | installing | restarting | confirming | updated | rolled_back | failed */
    val state: String = "idle",
    val progress: String? = null,
    val busy: List<HubUpdateBusy> = emptyList(),
    val error: String? = null,
    val auto: Boolean = false,
    @SerialName("auto_notice") val autoNotice: Boolean = false,
    @SerialName("hide_update_notice") val hideUpdateNotice: Boolean? = null,
    @SerialName("last_check") val lastCheck: String? = null,
    val confirmed: Boolean = true,
    /** A Docker hub's image. */
    val image: HubImage? = null,
    /** release | beta | web-dev */
    val source: String? = null,
    /** Development update & backup configuration when the hub supports web-dev backups. */
    val development: HubUpdateDevelopment? = null,
    /** Latest backup snapshot summary created by the hub. */
    val backup: HubUpdateBackupSummary? = null,
    /** Controlled upgrade preflight risk, affected client list (authorized HTTP only), checks, and install attempt. */
    val upgrade: HubUpgradeStatus? = null,
    /** Scoped in-memory confirmation token for `client_compat_warning`; absent in broadcasts and hard blocks. */
    @SerialName("confirm_client_compat") val confirmClientCompat: String? = null,
) {
    /** Doing something the page shows progress for (no buttons meanwhile). */
    val working: Boolean get() = state in WorkingStates

    /** A hard block, recovery lock, or unrecognized future risk value forbids installation and can never be confirmed away. */
    val isHardBlocked: Boolean
        get() = when (val risk = upgrade?.risk) {
            HubUpgradeRisk.HardBlock -> true
            is HubUpgradeRisk.Unknown -> risk.raw.isNotBlank()
            HubUpgradeRisk.ClientCompatWarning, null -> false
        } || upgrade?.attempt?.phase == HubUpgradePhase.RecoveryBlocked

    /** Candidate would disconnect incompatible apps: pauses auto-update and requires explicit manual confirmation. */
    val isClientCompatWarning: Boolean
        get() = !isHardBlocked && upgrade?.risk == HubUpgradeRisk.ClientCompatWarning

    /** Auto-update is enabled but paused because this candidate would disconnect incompatible apps. */
    val isAutoPausedForClientCompat: Boolean
        get() = auto && isClientCompatWarning && latest?.newer == true && !working

    /** The channel of the currently running hub binary (`web-dev-*` builds report channel `release` on the wire). */
    val runningChannel: String
        get() = if (version.startsWith("web-dev-")) "web-dev" else channel

    /** The active update source (`release` | `beta` | `web-dev`), defaulting to `release` when omitted by older hubs. */
    val effectiveSource: String
        get() = source?.takeIf { it.isNotBlank() } ?: "release"

    companion object {
        /** Whether [state] represents an in-progress update phase. */
        fun isWorkingState(state: String): Boolean = state in WorkingStates
    }
}

private val WorkingStates = setOf(
    "resolving",
    "building",
    "applying_backup",
    "backing_up",
    "downloading",
    "waiting_idle",
    "installing",
    "restarting",
    "confirming",
)

/** Development update and pre-upgrade backup settings reported on `GET /api/v1/hub/update`. */
@Serializable
data class HubUpdateDevelopment(
    val configured: Boolean = false,
    val why: String? = null,
    val branch: String = "",
    @SerialName("current_commit") val currentCommit: String? = null,
    @SerialName("current_updated_at") val currentUpdatedAt: String? = null,
    @SerialName("backup_directory") val backupDirectory: String? = null,
    @SerialName("backup_default_directory") val backupDefaultDirectory: String? = null,
    @SerialName("backup_directory_is_default") val backupDirectoryIsDefault: Boolean? = null,
    @SerialName("backup_retain") val backupRetain: Int? = null,
    @SerialName("builtin_quiesce") val builtinQuiesce: Boolean = false,
)

/** Summary of the most recent backup snapshot recorded on [HubUpdateStatus]. */
@Serializable
data class HubUpdateBackupSummary(
    val id: String = "",
    val retained: Int = 0,
    val pruned: List<String>? = null,
)

/** The newest release (or a Docker hub's newest image tag). */
@Serializable
data class HubRelease(
    val version: String = "",
    val build: Long = 0,
    val released: String? = null,
    val notes: String? = null,
    val newer: Boolean = false,
    /** Went back before: not installed automatically. */
    val bad: Boolean = false,
    /** Why auto-update does not install this newer one by itself, for people. */
    val held: String? = null,
)

/** Something the restart would interrupt. */
@Serializable
data class HubUpdateBusy(
    @SerialName("machine_id") val machineId: String = "",
    val machine: String = "",
    @SerialName("session_id") val sessionId: String? = null,
    val title: String = "",
)

/** The image a Docker hub runs: a pinned tag has to be changed in .env to get a newer one. */
@Serializable
data class HubImage(val name: String = "", val tag: String = "", val pinned: Boolean = false)

/** One update in the hub's history. */
@Serializable
data class HubUpdateRecord(
    @SerialName("from_version") val fromVersion: String = "",
    @SerialName("to_version") val toVersion: String = "",
    @SerialName("to_build") val toBuild: Long = 0,
    val started: String? = null,
    val ended: String? = null,
    /** updated | rolled_back | failed | held */
    val result: String = "",
    val reason: String? = null,
    val auto: Boolean = false,
)
