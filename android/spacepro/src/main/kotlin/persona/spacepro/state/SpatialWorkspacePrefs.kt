package persona.spacepro.state

import android.content.Context
import androidx.core.content.edit
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey

/**
 * Persisted companion multi-window layout for a PICO Space Pro spatial desk: remembers the last popped
 * detached Agent window, Remote Screen computer, and Overview glance preference for 1-pinch restore.
 */
data class SpatialWorkspaceSnapshot(
    val detachedAgentKey: SessionKey? = null,
    val remoteScreenMachineId: String? = null,
    val overviewOpen: Boolean = false,
) {
    val hasCompanionTarget: Boolean
        get() = detachedAgentKey != null || !remoteScreenMachineId.isNullOrBlank() || overviewOpen
}

/** Pure Kotlin JSON codec + SharedPreferences wrapper resilient to corrupted/partial stored data. */
object SpatialWorkspacePrefs {
    private const val PREFS_NAME = "persona_spacepro_workspace"
    private const val KEY_SNAPSHOT = "spatial_workspace_snapshot_v1"

    fun encode(snapshot: SpatialWorkspaceSnapshot): String = buildJsonObject {
        snapshot.detachedAgentKey?.let { key ->
            if (key.machineId.isNotBlank() && key.sessionId.isNotBlank()) {
                put("agent_machine_id", key.machineId)
                put("agent_session_id", key.sessionId)
            }
        }
        snapshot.remoteScreenMachineId?.trim()?.takeIf(String::isNotEmpty)?.let { machineId ->
            put("screen_machine_id", machineId)
        }
        put("overview_open", snapshot.overviewOpen)
    }.toString()

    fun decode(raw: String?): SpatialWorkspaceSnapshot? {
        val text = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val obj = runCatching { JsonCodec.parseToJsonElement(text).jsonObject }.getOrNull() ?: return null
        val agentMachine = obj.stringField("agent_machine_id")
        val agentSession = obj.stringField("agent_session_id")
        val agentKey = if (agentMachine != null && agentSession != null) {
            SessionKey(agentMachine, agentSession)
        } else {
            null
        }
        val screenMachineId = obj.stringField("screen_machine_id")
        val overview = (obj["overview_open"] as? JsonPrimitive)?.booleanOrNull ?: false
        val snapshot = SpatialWorkspaceSnapshot(
            detachedAgentKey = agentKey,
            remoteScreenMachineId = screenMachineId,
            overviewOpen = overview,
        )
        return snapshot.takeIf { it.hasCompanionTarget }
    }

    /** Filters [snapshot] strictly against live [state] so stale or foreign-hub targets are never reopened. */
    fun resolveAvailable(snapshot: SpatialWorkspaceSnapshot?, state: SpatialUiState): SpatialWorkspaceSnapshot? {
        if (snapshot == null || state.workspaceMode == WorkspaceMode.Unpaired) return null
        val validAgent = snapshot.detachedAgentKey?.takeIf { key ->
            state.sessions.any { !it.assistant && it.key == key }
        }
        val validScreen = snapshot.remoteScreenMachineId?.takeIf { id ->
            state.machines.any { it.id == id && it.online }
        }
        val validOverview = snapshot.overviewOpen
        val resolved = SpatialWorkspaceSnapshot(
            detachedAgentKey = validAgent,
            remoteScreenMachineId = validScreen,
            overviewOpen = validOverview,
        )
        return resolved.takeIf { it.hasCompanionTarget }
    }

    fun load(context: Context): SpatialWorkspaceSnapshot? = runCatching {
        val raw = context.applicationContext
            .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_SNAPSHOT, null)
        decode(raw)
    }.getOrNull()

    fun save(context: Context, snapshot: SpatialWorkspaceSnapshot) {
        val _ = runCatching {
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit {
                    if (snapshot.hasCompanionTarget) {
                        putString(KEY_SNAPSHOT, encode(snapshot))
                    } else {
                        remove(KEY_SNAPSHOT)
                    }
                }
        }
    }

    private fun JsonObject.stringField(key: String): String? =
        (this[key] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
}
