package persona.feature.terminal

import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.designsystem.AppStyleStore

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TerminalPreferencesTest {
    @Test fun terminalReadsTheSameDevicePreferenceAsLabs() {
        val context = RuntimeEnvironment.getApplication()
        val styleStore = AppStyleStore(context)
        val preferences = SharedTerminalPreferences(context, styleStore)
        assertFalse(preferences.nativeVtEnabled)
        styleStore.setTerminalNativeVt(true)
        assertTrue(preferences.nativeVtEnabled)
        assertTrue(SharedTerminalPreferences(context, AppStyleStore(context)).nativeVtEnabled)
        assertFalse(SharedTerminalPreferences(context, null).nativeVtEnabled)
        assertFalse(MemoryTerminalPreferences().nativeVtEnabled)
        styleStore.setTerminalNativeVt(false)
        assertFalse(preferences.nativeVtEnabled)
        assertFalse(SharedTerminalPreferences(context, AppStyleStore(context)).nativeVtEnabled)
    }
}
