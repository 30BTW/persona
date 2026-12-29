package persona.core.designsystem

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextLayoutResult
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/** P0-04: DraftPreview shows the full body through an explicit expand instead of a fixed unexpandable truncation. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class DraftPreviewExpandTest {
    @get:Rule val rule = createComposeRule()

    private val longText = (1..10).joinToString("\n") { "Draft line $it" }

    private fun layoutOf(): TextLayoutResult {
        val layouts = mutableListOf<TextLayoutResult>()
        val ok = rule.onNodeWithTag("draft-preview-text").fetchSemanticsNode()
            .config[SemanticsActions.GetTextLayoutResult].action!!(layouts)
        assertTrue(ok)
        return layouts.last()
    }

    @Test
    fun draftPreviewExpandsToFullTextInEveryStyle() {
        var style by mutableStateOf(AppStyle.Glass)
        rule.setContent {
            PersonaTheme(style = style, darkTheme = false, reduceMotion = true) {
                DraftPreview(longText)
            }
        }
        for (candidate in listOf(AppStyle.Glass, AppStyle.Brief, AppStyle.Board)) {
            rule.runOnIdle { style = candidate }
            rule.waitForIdle()
            rule.onNodeWithTag("draft-preview-expand").assertExists()
            val collapsed = layoutOf()
            assertTrue("$candidate collapsed preview is folded", collapsed.hasVisualOverflow)
            assertEquals("$candidate collapsed lines", if (candidate == AppStyle.Brief) 4 else 5, collapsed.lineCount)

            rule.onNodeWithTag("draft-preview-expand").performClick()
            rule.waitForIdle()
            val expanded = layoutOf()
            assertFalse("$candidate expanded preview shows full text", expanded.hasVisualOverflow)
            assertEquals("$candidate expanded lines", 10, expanded.lineCount)

            rule.onNodeWithTag("draft-preview-expand").performClick()
            rule.waitForIdle()
        }
    }
}
