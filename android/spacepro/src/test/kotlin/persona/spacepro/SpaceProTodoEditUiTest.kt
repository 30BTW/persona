package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import java.time.LocalDate
import java.time.ZoneOffset
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Todo
import persona.spacepro.state.SpatialTodosWorkbenchState
import persona.spacepro.ui.SpatialTodoManagePanel
import persona.spacepro.ui.TodosDeepCallbacks

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w1200dp-h840dp-mdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProTodoEditUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    private var row by mutableStateOf(Todo("task", title = "Pack"))
    private val edits = mutableListOf<Pair<String?, String?>>()

    private fun openEditor() {
        val callbacks = TodosDeepCallbacks(onUpdateDetails = { id, title, notes ->
            assertEquals("task", id)
            edits += title to notes
        })
        rule.setContent {
            SpatialTodoManagePanel(
                todo = row, busy = false, todosState = SpatialTodosWorkbenchState(),
                zone = ZoneOffset.UTC, today = LocalDate.of(2026, 12, 20), callbacks = callbacks,
            )
        }
        rule.onNodeWithText("Edit").performClick()
    }

    @Test fun renamingASummaryOmitsNotesEvenIfDetailsArriveDuringEditing() {
        openEditor()
        rule.onNodeWithContentDescription("To-do title").performTextReplacement("Pack a bag")
        rule.runOnIdle { row = row.copy(notes = "Bring keys") }
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf("Pack a bag" to null), edits) }
    }

    @Test fun clearingNotesOmitsTheTitleEvenIfItChangedRemotely() {
        row = row.copy(notes = "Bring keys")
        openEditor()
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("")
        rule.runOnIdle { row = row.copy(title = "Pack for Friday") }
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf(null to ""), edits) }
    }

    @Test fun deletingTheLastBlankLineIsAnExplicitNotesEdit() {
        row = row.copy(notes = "Bring keys\n\n")
        openEditor()
        rule.onNodeWithContentDescription("Notes (optional)").performTextReplacement("Bring keys")
        rule.onNodeWithText("Save changes").performClick()
        rule.runOnIdle { assertEquals(listOf(null to "Bring keys"), edits) }
    }

    @Test fun revertingChangesClosesWithoutWritingOrReplacingRemoteEdits() {
        openEditor()
        val title = rule.onNodeWithContentDescription("To-do title")
        title.performTextReplacement("Pack a bag")
        title.performTextReplacement("Pack")
        rule.runOnIdle { row = row.copy(title = "Pack for Friday", notes = "Bring keys") }
        rule.onNodeWithText("Save changes").performClick()
        rule.onNodeWithText("Edit").performClick()
        rule.onNodeWithText("Pack for Friday").assertExists()
        rule.onNodeWithText("Bring keys").assertExists()
        rule.runOnIdle { assertEquals(emptyList<Pair<String?, String?>>(), edits) }
    }
}
