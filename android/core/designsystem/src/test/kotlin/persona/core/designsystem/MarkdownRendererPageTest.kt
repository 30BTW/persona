package persona.core.designsystem

import android.os.Looper
import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.activity.ComponentActivity
import androidx.core.view.children
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.designsystem.MarkdownRenderer.Kind

/** The hidden page the pictures are drawn on. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class MarkdownRendererPageTest {
    private fun await(what: String, done: () -> Boolean) {
        repeat(500) {
            shadowOf(Looper.getMainLooper()).idle()
            if (done()) return
            Thread.sleep(10)
        }
        throw AssertionError("never $what")
    }

    @Test fun aCancelledDrawingLeavesThePageLoadingForTheNextOne() {
        val controller = Robolectric.buildActivity(ComponentActivity::class.java).setup()
        val host = View(controller.get()).also(controller.get()::setContentView)
        val scope = CoroutineScope(Dispatchers.Main)
        fun pages() = (controller.get().window.decorView as ViewGroup).children.filterIsInstance<WebView>().toList()
        fun draw(source: String): Job = scope.launch { val _ = MarkdownRenderer.image(host, Kind.Mermaid, source, dark = false, points = 12f) }
        val first = draw("first")
        await("a page") { pages().isNotEmpty() }
        val page = pages().single()
        first.cancel()
        await("cancelled") { first.isCompleted }
        val second = draw("second")
        repeat(20) { shadowOf(Looper.getMainLooper()).idle(); Thread.sleep(10) }
        assertEquals(listOf(page), pages())
        assertFalse(shadowOf(page).wasDestroyCalled())
        shadowOf(page).webViewClient.onPageFinished(page, "")
        await("drawn on that page") { shadowOf(page).lastEvaluatedJavascript?.contains("\"second\"") == true }
        assertTrue(first.isCancelled)
        scope.cancel()
        await("stopped") { second.isCompleted } // the renderer's lock outlives the test
        controller.pause().stop().destroy()
    }
}
