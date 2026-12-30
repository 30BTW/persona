package persona.android.di

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

/** Disconnecting clears the local data the dialog promises (#4990). */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = Application::class)
class PairingCleanupTest {
    private val app: Application = ApplicationProvider.getApplicationContext()
    private val opened = listOf("files-audio", "files-share", "shared", "files-pdf", "files-pdf-whole", "files-image", "files-video", "files-office", "files-sheet")

    @Test fun disconnectingRemovesFilesOpenedFromTheHub() {
        opened.forEach { File(app.cacheDir, "$it/opened.bin").apply { parentFile!!.mkdirs() }.writeText("hub file") }
        clearUnversionedPairingData(app, disconnect = true)
        opened.forEach { assertFalse("cache/$it should be gone", File(app.cacheDir, it).exists()) }
    }

    /** The GitHub star prompts are this phone's, not the pairing's (#5761): a re-pairing asks nothing again. */
    @Test fun disconnectingKeepsTheStarPrompts() {
        persona.core.designsystem.StarPromptStore(app).run { launched(); starred() }
        clearUnversionedPairingData(app, disconnect = true)
        val kept = persona.core.designsystem.StarPromptStore(app).state.value
        assertTrue(kept.done)
        assertEquals(1, kept.launches)
    }

    @Test fun startingUpKeepsThem() {
        clearUnversionedPairingData(app)
        opened.forEach { File(app.cacheDir, "$it/opened.bin").apply { parentFile!!.mkdirs() }.writeText("hub file") }
        clearUnversionedPairingData(app)
        opened.forEach { assertTrue(File(app.cacheDir, "$it/opened.bin").exists()) }
    }

    @Test fun disconnectingClearsMessageAndDraftPreferences() {
        seedSensitivePairingPrefs()

        clearUnversionedPairingData(app, disconnect = true)

        sensitivePairingPrefs.forEach { name ->
            assertTrue(
                "SharedPreferences '$name' should be empty after disconnect",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }
        assertTrue(
            app.getSharedPreferences("notify_recovery", Application.MODE_PRIVATE).contains("last_exit"),
        )
    }

    @Test fun startingUpKeepsMessageAndDraftPreferences() {
        seedSensitivePairingPrefs()

        clearUnversionedPairingData(app)
        sensitivePairingPrefs.forEach { name ->
            assertFalse(
                "Initial startup without disconnect must keep '$name'",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }

        clearUnversionedPairingData(app, disconnect = false)
        sensitivePairingPrefs.forEach { name ->
            assertFalse(
                "Repeated startup without disconnect must keep '$name'",
                app.getSharedPreferences(name, Application.MODE_PRIVATE).all.isEmpty(),
            )
        }
    }

    private val sensitivePairingPrefs = listOf(
        "persona_own_sends",
        "conversation_widget_bindings",
        "assistant-failed-start",
        "closed_recaps",
        "auto_degraded_dismissed",
        "decision_cards_shown",
        "finished_cleared",
        "request-drafts-v1",
    )

    private fun seedSensitivePairingPrefs() {
        check(
            app.getSharedPreferences("persona_own_sends", Application.MODE_PRIVATE).edit()
                .putString("state_v1", """{"entries":[{"chat":"host-1/session-1","id":"msg-1","text":"sent body","image_count":0,"at":1000}],"restored":[]}""")
                .commit(),
        )
        check(
            app.getSharedPreferences("conversation_widget_bindings", Application.MODE_PRIVATE).edit()
                .putString(
                    "widget_101",
                    """{"pairing":"space-a","machine_id":"peer-one","session_id":"conv-1","title_snapshot":"Planning Notes","kind":"assistant"}""",
                )
                .commit(),
        )
        check(
            app.getSharedPreferences("assistant-failed-start", Application.MODE_PRIVATE).edit()
                .putString("main.text", "failed first message")
                .putString("main.reason", "offline")
                .commit(),
        )
        check(
            app.getSharedPreferences("closed_recaps", Application.MODE_PRIVATE).edit()
                .putString("host-1/session-1", "1000 recap-1")
                .commit(),
        )
        check(
            app.getSharedPreferences("auto_degraded_dismissed", Application.MODE_PRIVATE).edit()
                .putLong("host-1/session-1", 1000L)
                .commit(),
        )
        check(
            app.getSharedPreferences("decision_cards_shown", Application.MODE_PRIVATE).edit()
                .putString("sessions", """["host-1/session-1"]""")
                .putString("cards:host-1/session-1", """["card-1"]""")
                .commit(),
        )
        check(
            app.getSharedPreferences("finished_cleared", Application.MODE_PRIVATE).edit()
                .putLong("task-1", 1000L)
                .commit(),
        )
        check(
            app.getSharedPreferences("request-drafts-v1", Application.MODE_PRIVATE).edit()
                .putString("scope-1:req-1", """{"note":"draft reply"}""")
                .commit(),
        )
    }
}
