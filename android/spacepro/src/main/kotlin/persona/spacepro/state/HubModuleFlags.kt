package persona.spacepro.state

import android.content.Context
import androidx.core.content.edit

/**
 * The module flags a hub publishes (`modules` and `module.<id>`), and the one rule this app reads from them: a hub's
 * computers offer their live screens unless it publishes module flags without `module.screen-share`. An older hub sends
 * no flags and keeps them. This is `ModuleRegistry.isActive` of `core/moduleapi`; that project brings the phone's design
 * system along, which the headset app does not carry.
 */
internal object HubModuleFlags {
    private const val MARKER = "modules"
    private const val SCREEN_SHARE = "module.screen-share"
    private const val PREFS_NAME = "persona_spacepro_hub_modules"

    /** The module flags among [features]; empty for a hub that publishes none. */
    fun of(features: Collection<String>): Set<String> =
        if (MARKER in features) features.filterTo(HashSet()) { it == MARKER || it.startsWith("module.") } else emptySet()

    fun offersLiveScreens(flags: Set<String>): Boolean = MARKER !in flags || SCREEN_SHARE in flags

    /** The flags last known for [hubId], which stand until its first hello. */
    fun load(context: Context, hubId: String): Set<String> =
        prefs(context).getStringSet(hubId, null)?.toSet().orEmpty()

    fun save(context: Context, hubId: String, flags: Set<String>) = prefs(context).edit {
        if (flags.isEmpty()) remove(hubId) else putStringSet(hubId, flags)
    }

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
}
