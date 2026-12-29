package persona.spacepro.state

import android.content.Context
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.platform.SpatialBootReceiver

/** Keeps the resident assistant's choices on this headset. The tool switches start off and stay off until changed here. */
internal class SpatialResidentPrefsStore(private val context: Context) : SpatialResidentPrefs {
    private val prefs = context.getSharedPreferences("persona_spacepro_resident", Context.MODE_PRIVATE)

    override fun anchorEnabled(): Boolean = prefs.getBoolean(KEY_ANCHOR, true)

    override fun setAnchorEnabled(enabled: Boolean) = prefs.edit().putBoolean(KEY_ANCHOR, enabled).apply()

    override fun bootStartEnabled(): Boolean = SpatialBootReceiver.isEnabled(context)

    override fun setBootStartEnabled(enabled: Boolean) = SpatialBootReceiver.setEnabled(context, enabled)

    override fun toolSwitches(): HeadsetToolSwitches = HeadsetToolSwitches(
        masterEnabled = prefs.getBoolean(KEY_TOOLS_MASTER, false),
        enabledTools = prefs.getStringSet(KEY_TOOLS, emptySet()).orEmpty().mapNotNull(HeadsetPhoneTool::fromWire).toSet(),
    )

    override fun setToolSwitches(switches: HeadsetToolSwitches) = prefs.edit()
        .putBoolean(KEY_TOOLS_MASTER, switches.masterEnabled)
        .putStringSet(KEY_TOOLS, switches.enabledTools.mapTo(HashSet()) { it.wireName })
        .apply()

    private companion object {
        const val KEY_ANCHOR = "anchor_enabled"
        const val KEY_TOOLS_MASTER = "tools_master"
        const val KEY_TOOLS = "tools_enabled"
    }
}
