package persona.platform.notify

import persona.core.contracts.api.DeviceNotificationPreferences
import kotlinx.coroutines.flow.StateFlow

interface NotificationPreferencesSource {
    /** Those of the hub group selected in the app. */
    val preferences: StateFlow<DeviceNotificationPreferences?>
    suspend fun refreshPreferences(): DeviceNotificationPreferences?

    /** What is at hand of one hub group's, by its merged-id namespace: null for any but the group [preferences] is of. */
    fun knownPreferences(namespace: String?): DeviceNotificationPreferences? = preferences.value.takeIf { namespace == null }

    suspend fun refreshPreferencesForGroup(namespace: String?): DeviceNotificationPreferences? =
        refreshPreferencesForCatchUp()[namespace]

    /** One entry per open hub group, keyed by its merged-id namespace (null for the primary group). */
    suspend fun refreshPreferencesForCatchUp(): Map<String?, DeviceNotificationPreferences> =
        refreshPreferences()?.let { mapOf<String?, DeviceNotificationPreferences>(null to it) }.orEmpty()

    /** The namespaced machine id identifies which hub group's desktop presence applies; null is not known yet. */
    fun desktopOnline(machineId: String): Boolean? = null
}
