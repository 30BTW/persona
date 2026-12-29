package persona.feature.chat

import android.os.Looper
import android.view.ViewGroup
import android.webkit.WebView
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.core.view.children
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Duration
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.designsystem.PersonaTheme

/** What a reply that streams in asks the page of Markdown pictures to draw. Robolectric's WebView draws nothing, so the page is played here. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class StreamingDiagramTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private var text by mutableStateOf("")
    private var streaming by mutableStateOf(true)
    private val drawn = mutableListOf<String>()

    /** Lets the page load, answer what it was asked and be drawn. */
    private fun settle() = repeat(6) {
        rule.waitForIdle()
        Thread.sleep(10) // the picture's file on disk is looked for on another thread
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(500))
        val page = (rule.activity.window.decorView as ViewGroup).children.filterIsInstance<WebView>().firstOrNull() ?: return@repeat
        shadowOf(page).webViewClient.onPageFinished(page, "")
        shadowOf(Looper.getMainLooper()).idle()
        val asked = shadowOf(page).lastEvaluatedJavascript?.takeIf { "PersonaRender.done(" in it } ?: return@repeat
        if (asked in drawn) return@repeat
        drawn += asked
        val bridge = shadowOf(page).getJavascriptInterface("PersonaRender")
        bridge.javaClass.getMethod("done", Int::class.java, String::class.java).apply { isAccessible = true }
            .invoke(bridge, asked.substringAfter("PersonaRender.done(").substringBefore(",").toInt(), "[0,0,300,200]")
    }

    private fun reply(text: String, streaming: Boolean = true) {
        this.text = text
        this.streaming = streaming
        settle()
    }

    private fun show() = rule.setContent {
        PersonaTheme(reduceMotion = true) { StreamingReplyMarkdown(text, id = "reply", streaming = streaming) }
    }

    @Test fun aDiagramIsDrawnOnceWhenItsFenceCloses() {
        show()
        var written = "Here it is:\n\n```mermaid\nflowchart TD\n"
        for (n in 1..5) {
            written += "  A$n --> A${n + 1}\n"
            reply(written)
            assertEquals("after line $n", emptyList<String>(), drawn)
        }
        reply("$written```\n")
        reply("$written```\n\nAnd the reply goes on.")
        reply("$written```\n\nAnd the reply goes on.", streaming = false)
        assertEquals(1, drawn.size)
        assertEquals(true, "A5 --> A6" in drawn.single())
    }

    @Test fun aReplyThatEndsWithoutClosingItsFenceDrawsIt() {
        show()
        val written = "- a list\n\n  ```mermaid\n  flowchart LR\n  B1 --> B2\n"
        reply(written)
        assertEquals(emptyList<String>(), drawn)
        reply(written, streaming = false)
        assertEquals(1, drawn.size)
    }
}
