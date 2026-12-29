package persona.feature.assistant

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.NavigationWire
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h820dp-xhdpi")
class PersonalSidebarTest {
    @get:Rule val rule = createComposeRule()

    @Test fun sharedChecklistChoiceOpensOnlyThePersonalList() {
        var night by mutableStateOf(false)
        var opened = ""
        var available by mutableStateOf(true)
        // The same saved Web choice before and after the manager supplies the
        // existing Android spelling. Keep the actual drawer and route callback.
        val previous = NavigationWire.decode(
            """{"pages":{"order":[],"shown":["tasks","personal-todos","routines"],"hidden":[]},
                "sidebar_enabled":["tasks","personal-todos","routines"]}""",
        )
        val paired = NavigationWire.decode(
            """{"pages":{"order":[],"shown":["tasks","personal-todos","todos","routines"],"hidden":[]},
                "sidebar_enabled":["tasks","personal-todos","routines","todos"]}""",
        )
        var navigation by mutableStateOf(previous)
        rule.setContent {
            PersonaTheme(darkTheme = night, reduceMotion = true) {
                val entries = buildSidebarPageEntries(
                    onInbox = null, inboxCount = 0, showTodos = true, onTodos = { opened = "legacy" },
                    todoCount = 0, showSchedule = true, showKnowledge = false, onHealth = null,
                    onInfo = {}, pages = emptyList(), onPage = {}, shadedPlace = null,
                    tasksSplit = SidebarTasksSplit({ opened = "tasks" }, if (available) ({ opened = "personal" }) else null),
                )
                LazyColumn(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    sidebarPageSections(
                        entries = entries, prefs = requireNotNull(navigation.pages),
                        sidebarEnabled = navigation.sidebarEnabled.orEmpty(),
                        sidebarOmitted = navigation.sidebarOmitted.orEmpty(),
                        drawer = false, merged = false,
                        moreExpanded = true, onToggleMore = {},
                    )
                }
            }
        }
        val directory = File("build/personal-sidebar").apply { mkdirs() }
        fun capture(stage: String, dark: Boolean) {
            rule.runOnIdle { night = dark }
            rule.waitForIdle()
            File(directory, "$stage-dark-$dark.png").outputStream().use {
                rule.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it)
            }
        }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(0)
        for (dark in listOf(false, true)) capture("before", dark)
        rule.runOnIdle { navigation = paired }
        for (dark in listOf(false, true)) capture("after", dark)
        rule.onNodeWithText("Personal To-dos").performClick()
        assertEquals("personal", opened)
        rule.runOnIdle { navigation = paired.copy(sidebarEnabled = listOf("tasks", "todos", "routines")) }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(1)
        rule.runOnIdle { navigation = paired.copy(sidebarOmitted = listOf("personal-todos", "todos")) }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(0)
        rule.runOnIdle { navigation = paired.copy(sidebarEnabled = listOf("tasks", "routines")) }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(0)
        rule.runOnIdle { navigation = paired }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(1)
        rule.runOnIdle { available = false }
        rule.onAllNodesWithText("Personal To-dos").assertCountEquals(0)
        rule.onNodeWithText("Tasks").performClick()
        assertEquals("tasks", opened)
    }
}
