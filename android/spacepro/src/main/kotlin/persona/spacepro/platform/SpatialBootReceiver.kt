package persona.spacepro.platform

import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.util.Log

/**
 * Starts the resident hub connection service after boot or package replacement.
 *
 * Only the `specialUse` connection service is started: microphone capture is never attached at boot and is added on
 * demand only while the person is speaking, then removed.
 *
 * The manifest leaves the receiver disabled. Android keeps the choice made through [setEnabled], over restarts and
 * updates too, so the component's own state is the setting.
 */
class SpatialBootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        try {
            SpatialHubService.start(context)
        } catch (failure: RuntimeException) {
            Log.w(SpatialHubService.TAG, "Boot start failed: ${failure.javaClass.simpleName}")
        }
    }

    internal companion object {
        fun isEnabled(context: Context): Boolean =
            context.packageManager.getComponentEnabledSetting(component(context)) == PackageManager.COMPONENT_ENABLED_STATE_ENABLED

        fun setEnabled(context: Context, enabled: Boolean) = context.packageManager.setComponentEnabledSetting(
            component(context),
            if (enabled) PackageManager.COMPONENT_ENABLED_STATE_ENABLED else PackageManager.COMPONENT_ENABLED_STATE_DISABLED,
            PackageManager.DONT_KILL_APP,
        )

        private fun component(context: Context) = ComponentName(context, SpatialBootReceiver::class.java)
    }
}
