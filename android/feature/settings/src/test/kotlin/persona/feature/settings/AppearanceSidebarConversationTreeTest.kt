package persona.feature.settings

import android.content.Context
import android.content.res.Configuration
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performScrollTo
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import java.util.Locale

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h1200dp")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class AppearanceSidebarConversationTreeTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Before
    @After
    fun clearPreferences() {
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test fun appearanceSettingsOmitsSidebarConversationTreeToggleAndPreview() {
        // Legacy SharedPreferences value must be ignored and never surface the removed option.
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE)
            .edit().putBoolean("sidebar_conversation_tree", true).commit()
        val store = AppStyleStore(rule.activity)
        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(darkTheme = false, reduceMotion = true) {
                    AppearanceSettings(Modifier.background(PersonaTheme.palette.background).verticalScroll(rememberScrollState()))
                }
            }
        }
        rule.onNodeWithText("Icons & Navigation").performScrollTo().assertExists()
        rule.onNodeWithTag("settings-sidebar-conversation-tree").assertDoesNotExist()
        rule.onNodeWithTag("settings-sidebar-conversation-tree-option").assertDoesNotExist()
        rule.onNodeWithText("Expand tasks & agents in sidebar").assertDoesNotExist()
        rule.onNodeWithText("Preview · After").assertDoesNotExist()
        rule.onNodeWithText("Preview · Before").assertDoesNotExist()
    }

    @Test fun removedSidebarConversationTreeTitlesDoNotMatchAppearanceSearch() {
        val removedQueries = mapOf(
            "en" to "Expand tasks & agents in sidebar",
            "zh-CN" to "侧栏展开对话任务与 Agent",
            "ja" to "サイドバーでタスクとエージェントを展開",
        )
        for ((language, query) in removedQueries) {
            val config = Configuration(rule.activity.resources.configuration).apply {
                setLocale(Locale.forLanguageTag(language))
            }
            val resources = rule.activity.createConfigurationContext(config).resources
            assertFalse(
                "Removed toggle title '$query' must not match Appearance search for $language",
                settingsSearchMatches(
                    query,
                    resources.getString(R.string.settings_style_title),
                    aliases = resources.getString(R.string.settings_search_appearance_aliases),
                ),
            )
        }
    }
}
