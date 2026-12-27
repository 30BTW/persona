package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.test.TestScope
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.SessionKey
import persona.core.designsystem.PersonaTheme

/** The composer while the hub still owes the last words: "Transcribing…" under what it heard so far, light and dark. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h640dp-xhdpi")
class HubDictationShotsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun aStoppedHubRecordingSaysItIsTranscribing() {
        var dark by mutableStateOf(false)
        lateinit var listener: DictationSession.Listener
        // This scope's time stands still, so the wait for the last words is not over before the picture is taken.
        val session = DictationSession(TestScope(), open = {
            listener = it
            object : DictationSession.Input {
                override val remote = true
                override fun start() {}
                override fun stop() {}
                override fun close() {}
            }
        }, hasPermission = { true }, askPermission = {}, keep = {}, error = {})
        val state = ChatComposerState()
        rule.setContent {
            val control = remember { DictationControl(session) {} }
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").width(400.dp).background(PersonaTheme.palette.background).padding(vertical = 8.dp)) {
                    ChatComposer(SessionKey("box", "s1"), state, working = false, sending = false, canClear = true, service = null,
                        onSend = {}, onCommand = {}, onNotice = {}, dictate = control)
                }
            }
        }
        val out = File(System.getProperty("persona.shots") ?: "build/hub-dictation-shots").apply { mkdirs() }
        fun shot(name: String) {
            for (d in listOf(false, true)) {
                rule.runOnIdle { dark = d }
                rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out, "$name-${if (d) "dark" else "light"}.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            }
        }
        rule.runOnIdle { session.tap(); listener.partial("Please review this PR and") }
        rule.onNodeWithText("Listening…").assertExists()
        shot("1-listening")
        rule.runOnIdle { session.tap() }
        rule.onNodeWithText("Transcribing…").assertExists()
        rule.onNodeWithText("Please review this PR and").assertExists()
        shot("2-transcribing")
        rule.runOnIdle { session.finish(false) }
    }
}
