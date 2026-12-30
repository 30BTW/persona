package persona.feature.chat

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.designsystem.PersonaTheme

/**
 * Direction chat `/clear` interception in [ChatComposer] and [dispatchComposerSend] (#48782):
 * - Bare `/clear` (case-insensitive, trimmed, no attachments/extraContent/skills) routes to [LocalDirectionChatClear]
 *   instead of raw session send, even while eligibility is still probing or busy.
 * - Picking `/clear` in the `/` list uses the direction-specific description and triggers [LocalDirectionChatClear].
 * - Failed clear restores `/clear` to the input field.
 * - Attachments, extra context, extra words, main chat [LocalMainChatClear], and ordinary non-direction chats keep
 *   their own behavior without interference.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class DirectionClearComposerTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val state = ChatComposerState()
    private val directionClears = mutableListOf<() -> Unit>()
    private val mainClears = mutableListOf<() -> Unit>()
    private var sent = 0

    private fun mount(
        directionClear: DirectionChatClear? = DirectionChatClear(
            offeredProvider = { true },
            interceptsProvider = { true },
            clear = { onStart, onFailed ->
                onStart()
                directionClears += onFailed
            },
        ),
        mainClear: MainChatClear? = null,
        extraContent: Boolean = false,
        assistant: Boolean = true,
    ) {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(
                    LocalDirectionChatClear provides directionClear,
                    LocalMainChatClear provides mainClear,
                ) {
                    ChatComposer(
                        SessionKey("mac", "dir-1"),
                        state,
                        working = false,
                        sending = false,
                        canClear = false,
                        service = null,
                        onSend = { sent++ },
                        onCommand = {},
                        onNotice = {},
                        extraContent = extraContent,
                        assistantChat = assistant,
                    )
                }
            }
        }
    }

    private fun type(text: String) = rule.runOnIdle { state.value = TextFieldValue(text, TextRange(text.length)) }

    @Test fun bareClearWithCaseAndWhitespaceInterceptsAndNeverCallsRawSend() {
        mount()
        for (draft in listOf("/clear", " /CLEAR ", "\t/Clear\n")) {
            type(draft)
            rule.onNodeWithContentDescription("Send").performClick()
            rule.runOnIdle {
                assertEquals("", state.value.text)
                assertEquals(0, sent)
            }
        }
        assertEquals(3, directionClears.size)
    }

    @Test fun failedDirectionClearRestoresSlashClearDraft() {
        mount()
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle { directionClears.single().invoke() }
        rule.runOnIdle {
            assertEquals("/clear", state.value.text)
            assertEquals(0, sent)
        }
    }

    @Test fun slashMenuOffersDirectionDetailOnlyWhenOffered() {
        mount()
        type("/cl")
        rule.onNodeWithText("Start fresh in this direction").assertExists()
        rule.onNodeWithText("/clear").performClick()
        rule.runOnIdle {
            assertEquals(1, directionClears.size)
            assertEquals(0, sent)
            assertEquals("", state.value.text)
        }
    }

    @Test fun probingDirectionStillInterceptsTypedClearWithoutListingSlashItem() {
        mount(
            directionClear = DirectionChatClear(
                offeredProvider = { false },
                interceptsProvider = { true },
                clear = { onStart, onFailed ->
                    onStart()
                    directionClears += onFailed
                },
            ),
        )
        type("/cl")
        rule.onAllNodesWithText("/clear").assertCountEquals(0)
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(1, directionClears.size)
            assertEquals(0, sent)
        }
    }

    @Test fun clearWithExtraWordsOrAttachmentOrExtraContextSendsNormally() {
        mount(extraContent = false)
        type("/clear this note")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertTrue(directionClears.isEmpty())
            assertEquals(1, sent)
        }

        // With an attachment present, /clear is an ordinary message.
        val attached = ChatComposerState().apply {
            value = TextFieldValue("/clear", TextRange(6))
            attachments = listOf(ComposerAttachment(id = "a1", name = "doc.txt", uri = "content://doc", image = false))
        }
        var dispatchSends = 0
        var dispatchClears = 0
        val bridge = DirectionChatClear({ true }, { true }) { onStart, _ -> onStart(); dispatchClears++ }
        dispatchComposerSend(attached, extraContent = false, mainClear = null, onPermissions = null, onSend = { dispatchSends++ }, directionClear = bridge)
        assertEquals(0, dispatchClears)
        assertEquals(1, dispatchSends)

        // With extraContent (quoted context), /clear is an ordinary message.
        val quoted = ChatComposerState().apply { value = TextFieldValue("/clear", TextRange(6)) }
        dispatchComposerSend(quoted, extraContent = true, mainClear = null, onPermissions = null, onSend = { dispatchSends++ }, directionClear = bridge)
        assertEquals(0, dispatchClears)
        assertEquals(2, dispatchSends)
    }

    @Test fun mainChatClearTakesPrecedenceOverDirectionClear() {
        mount(mainClear = MainChatClear { onFailed -> mainClears += onFailed })
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertEquals(1, mainClears.size)
            assertTrue(directionClears.isEmpty())
            assertEquals(0, sent)
        }
    }

    @Test fun ordinaryChatWithoutDirectionClearSendsNormally() {
        mount(directionClear = null, mainClear = null)
        type("/clear")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.runOnIdle {
            assertTrue(directionClears.isEmpty())
            assertEquals(1, sent)
        }
    }
}
