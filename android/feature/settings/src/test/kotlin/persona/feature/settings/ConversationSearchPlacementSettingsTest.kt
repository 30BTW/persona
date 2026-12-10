package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ConversationSearchPlacementSettingsTest {
    @get:Rule val rule = createComposeRule()
    private val editor = Editor()
    private val regular = mutableStateOf(false)
    private val appStyle = mutableStateOf(AppStyle.Glass)
    private val dark = mutableStateOf(false)
    private val phone = UIPlacementScope("android:compact")
    private val tablet = UIPlacementScope("android:regular")
    private val region = UIPlacementRegionID("core/conversation.header")
    private val find = UIPlacementEntry(
        UIPlacementID("core/conversation.find"), UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.More,
    )
    private val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), region, entries = listOf(find)))
    private val recommendation = UIPlacementRecommendation("current", baseline)

    @Test fun choicesAndRestoreUseTheVisibleWindowScopeAndTheConfirmedSelection() {
        show(snapshot("legacy", accepted = false))
        rule.onNodeWithText("Show in More").assertIsSelected()
        rule.onNodeWithText("Restore default").assertIsNotEnabled()
        rule.onNodeWithText("Pin to top bar").performClick()
        rule.onNodeWithText("Saving layout…").assertExists()
        rule.onNodeWithText("Hide").assertIsNotEnabled()
        rule.onNodeWithText("Show in More").assertIsSelected()
        rule.runOnIdle {
            val (preview, change) = editor.edits.single()
            assertEquals("legacy", preview.layout.revision.raw)
            assertEquals(phone, change.target.scope)
            assertEquals(UIPlacementVisibility.Pinned, change.visibility)
            assertTrue(change.adoptBinding)
            editor.complete(snapshot("pinned", phone to UIPlacementVisibility.Pinned))
        }
        rule.onNodeWithText("Pin to top bar").assertIsSelected()
        rule.onNodeWithText("Hide").performClick()
        rule.runOnIdle {
            assertEquals(UIPlacementVisibility.Hidden, editor.edits.last().second.visibility)
            assertFalse(editor.edits.last().second.adoptBinding)
            editor.complete(snapshot("hidden", phone to UIPlacementVisibility.Hidden))
        }
        rule.onNodeWithText("Hide").assertIsSelected()

        rule.runOnIdle { regular.value = true }
        rule.onNodeWithText("Applies to tablets and other large Android windows on this hub.").assertExists()
        rule.onNodeWithText("Show in More").assertIsSelected()
        rule.onNodeWithText("Restore default").assertIsNotEnabled()
        rule.onNodeWithText("Pin to top bar").performClick()
        rule.runOnIdle {
            assertEquals(tablet, editor.edits.last().second.target.scope)
            editor.complete(snapshot("both", phone to UIPlacementVisibility.Hidden, tablet to UIPlacementVisibility.Pinned))
        }
        rule.onNodeWithText("Pin to top bar").assertIsSelected()
        rule.onNodeWithText("Show in More").performClick()
        rule.runOnIdle {
            assertEquals(UIPlacementVisibility.More, editor.edits.last().second.visibility)
            editor.complete(snapshot("more", phone to UIPlacementVisibility.Hidden, tablet to UIPlacementVisibility.More))
        }
        rule.onNodeWithText("Restore default").performClick()
        rule.runOnIdle {
            assertEquals(tablet, editor.edits.last().second.target.scope)
            assertNull(editor.edits.last().second.visibility)
            editor.complete(snapshot("restored", phone to UIPlacementVisibility.Hidden))
        }
        rule.onNodeWithText("Restore default").assertIsNotEnabled()
        rule.runOnIdle { regular.value = false }
        rule.onNodeWithText("Hide").assertIsSelected()
    }

    @Test fun legacyAndOfflineAreReadOnlyAndConflictShowsTheReconciledChoice() {
        show(null, UIPlacementAccess.Unsupported)
        rule.onNodeWithText("Update the hub to edit this layout.").assertExists()
        rule.onNodeWithText("Show in More").assertIsSelected().assertIsNotEnabled()
        rule.onNodeWithText("Pin to top bar").assertIsNotEnabled()
        rule.onNodeWithText("Restore default").assertIsNotEnabled()

        rule.runOnIdle { editor.state.value = UIPlacementEditorState(snapshot("ready"), UIPlacementAccess.Ready) }
        rule.onNodeWithText("Pin to top bar").performClick()
        rule.runOnIdle {
            editor.complete(snapshot("conflict", phone to UIPlacementVisibility.Hidden), UIPlacementEditResult.Conflict)
        }
        rule.onNodeWithText("The layout has changed. Review the current choice and try again.").assertExists()
        rule.onNodeWithText("Hide").assertIsSelected()
        rule.onNodeWithText("Restore default").assertIsEnabled()
        rule.runOnIdle { assertEquals(1, editor.edits.size) }

        rule.runOnIdle { editor.state.value = editor.state.value.copy(access = UIPlacementAccess.Unavailable) }
        rule.onNodeWithText("Layout editing is temporarily unavailable.", substring = true).assertExists()
        rule.onNodeWithText("Restore default").assertIsNotEnabled()
        rule.onNodeWithText("Hide").assertIsSelected().assertIsNotEnabled()
        rule.onNodeWithText("Try again").performClick()
        rule.runOnIdle {
            assertEquals(1, editor.refreshes)
            assertEquals(1, editor.edits.size)
        }
    }

    @Test fun rendersTheEditorInEveryStyleAndAppearance() = capture("standard")

    @Config(fontScale = 2f)
    @Test fun rendersTheEditorAtLargeTextSize() = capture("large-text")

    private fun capture(size: String) {
        show(snapshot("pinned", phone to UIPlacementVisibility.Pinned))
        val output = File("build/reports/tests/conversation-search-layout-shots").apply { mkdirs() }
        for (style in AppStyle.entries) for (isDark in listOf(false, true)) {
            rule.runOnIdle { appStyle.value = style; dark.value = isDark }
            rule.onNodeWithText("Pin to top bar").assertIsSelected().assertIsEnabled()
            rule.onNodeWithText("Restore default").assertIsEnabled()
            val theme = if (isDark) "dark" else "light"
            val image = rule.onNodeWithTag("editor").captureToImage().asAndroidBitmap()
            File(output, "$size-${style.name.lowercase()}-$theme.png").outputStream().use {
                assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    private fun show(snapshot: UIPlacementSnapshot?, access: UIPlacementAccess = UIPlacementAccess.Ready) {
        editor.state.value = UIPlacementEditorState(snapshot, access)
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true, style = appStyle.value) {
                CompositionLocalProvider(LocalWindowLayout provides WindowLayout(regular = regular.value)) {
                    Box(Modifier.width(360.dp).background(PersonaTheme.palette.background).testTag("editor")) {
                        ConversationSearchPlacementSettings(editor)
                    }
                }
            }
        }
    }

    private fun snapshot(
        revision: String,
        vararg placements: Pair<UIPlacementScope, UIPlacementVisibility>,
        accepted: Boolean = true,
    ) = UIPlacementSnapshot(
        UIPlacementLayout(
            revision = UIPlacementRevision(revision),
            baseline = if (accepted) baseline else emptyList(),
            overrides = placements.map { (scope, visibility) ->
                UIPlacementBucket(scope, region, entries = listOf(UIPlacementEntry(find.id, visibility = visibility)))
            },
        ),
        recommendation,
    )

    private class Editor : UIPlacementEditor {
        override val state = MutableStateFlow(UIPlacementEditorState())
        val edits = mutableListOf<Pair<UIPlacementSnapshot, UIPlacementVisibilityEdit>>()
        private val replies = Channel<UIPlacementEditResult>(Channel.UNLIMITED)
        var refreshes = 0

        override fun refresh() { refreshes++ }

        override suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementVisibilityEdit): UIPlacementEditResult {
            edits.add(preview to change)
            return replies.receive()
        }

        fun complete(snapshot: UIPlacementSnapshot, result: UIPlacementEditResult = UIPlacementEditResult.Saved) {
            state.value = UIPlacementEditorState(snapshot, UIPlacementAccess.Ready)
            assertTrue(replies.trySend(result).isSuccess)
        }
    }
}
