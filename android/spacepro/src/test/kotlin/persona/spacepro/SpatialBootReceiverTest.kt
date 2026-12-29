package persona.spacepro

import android.content.ComponentName
import android.content.Intent
import android.content.pm.PackageManager
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.spacepro.platform.SpatialBootReceiver
import persona.spacepro.state.SpatialResidentPrefsStore

/** Nothing of Persona runs at startup until the person asks for it. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = android.app.Application::class)
class SpatialBootReceiverTest {
    private val app = RuntimeEnvironment.getApplication()
    private val component = ComponentName(app, SpatialBootReceiver::class.java)
    private val prefs = SpatialResidentPrefsStore(app)

    @After fun restore() = app.packageManager.setComponentEnabledSetting(
        component, PackageManager.COMPONENT_ENABLED_STATE_DEFAULT, PackageManager.DONT_KILL_APP,
    )

    /** The receivers Android would call for [action]. */
    private fun receivers(action: String): List<String> =
        app.packageManager.queryBroadcastReceivers(Intent(action).setPackage(app.packageName), 0).map { it.activityInfo.name }

    @Test fun theManifestLeavesItOff() {
        val info = app.packageManager.getReceiverInfo(component, PackageManager.MATCH_DISABLED_COMPONENTS)
        assertFalse(info.enabled)
        assertFalse(prefs.bootStartEnabled())
        assertFalse(SpatialBootReceiver::class.java.name in receivers(Intent.ACTION_BOOT_COMPLETED))
    }

    @Test fun theSettingTurnsTheReceiverOnAndOff() {
        for (enabled in listOf(true, false, true)) {
            prefs.setBootStartEnabled(enabled)
            assertEquals(enabled, prefs.bootStartEnabled())
            assertEquals(enabled, SpatialResidentPrefsStore(app).bootStartEnabled())
            for (action in listOf(Intent.ACTION_BOOT_COMPLETED, Intent.ACTION_MY_PACKAGE_REPLACED)) {
                assertEquals(action, enabled, SpatialBootReceiver::class.java.name in receivers(action))
            }
        }
        assertTrue(SpatialBootReceiver.isEnabled(app))
    }
}
