package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.layout.Column
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.StateRestorationTester
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.BotRef
import persona.core.contracts.OrcaOnly
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.OutboxMessage
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

/** The page of a chat whose bot is handled in Orca only (#51008). Invented bots alone. PNGs in `build/bot-in-orca-shots/`. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class BotInOrcaPageTest {
    @get:Rule val rule = createComposeRule()

    private class Bots : AgentBots {
        override val bots = MutableStateFlow(emptyList<AgentBot>())
        override val orcaOnly = MutableStateFlow(OrcaOnly())
        override val restored = MutableStateFlow(true)
        var following = 0
        override suspend fun follow() { following++; try { awaitCancellation() } finally { following-- } }
    }

    private val key = SessionKey("box", "side1")
    private val service = Bots()
    private val blocked = OrcaOnly(setOf(BotRef("box", "b-1")))
    private var session by mutableStateOf<Session?>(Session("box", "side1", title = "Paint", bot = SessionBot("b-1", "Helper")))
    private val composer = ChatComposerState(ChatComposerDraft("Half a thought"))
    private var outbox by mutableStateOf(emptyList<OutboxMessage>())
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)
    private var left = 0

    /** A host as the two real ones are: the conversation stands behind the same question. */
    private fun page(): StateRestorationTester = StateRestorationTester(rule).also { tester ->
        tester.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                key(style, dark) {
                    val bot = rememberBotInOrca(key, session, service)
                    if (bot != null) BotInOrcaPage(bot, composer, outbox.unsentTo(key)) { left++ }
                    else Column { Text("The plan is ready."); androidx.compose.material3.TextField(composer.value, { composer.value = it }) }
                }
            }
        }
        rule.waitForIdle()
    }
    private fun held(state: OrcaOnly) { rule.runOnIdle { service.orcaOnly.value = state }; rule.waitForIdle() }
    private fun shows(conversation: Boolean) {
        rule.onAllNodesWithText("The plan is ready.").assertCountEquals(if (conversation) 1 else 0)
        rule.onAllNodesWithText("Handle this bot in Orca").assertCountEquals(if (conversation) 0 else 1)
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(if (conversation) 1 else 0)
    }

    @Test fun anOpenPageStaysAndSaysSoUntilItsChatIsBack() {
        page(); shows(conversation = true)
        assertEquals("a page of its own asks for nothing", 0, service.following)
        held(blocked); shows(conversation = false)
        rule.onNodeWithText("Helper").assertIsDisplayed()
        rule.onNodeWithText("Half a thought").assertIsDisplayed()
        assertEquals("it hears when the bot is free", 1, service.following)
        assertEquals("the page goes nowhere", 0, left)
        // Its row leaves the list; the bot is free before its chat is.
        rule.runOnIdle { session = null }; rule.waitForIdle(); shows(conversation = false)
        held(OrcaOnly(chats = setOf(key))); shows(conversation = false)
        held(OrcaOnly()); shows(conversation = true)
        assertEquals("Half a thought", composer.value.text)
        assertEquals(0, service.following)
    }

    @Test fun aRestartKnowsWhoseChatItWas() {
        val tester = page()
        rule.runOnIdle { session = null }; rule.waitForIdle()
        tester.emulateSavedInstanceStateRestore(); rule.waitForIdle()
        shows(conversation = true)
        held(blocked); shows(conversation = false)
        rule.onNodeWithText("Helper").assertIsDisplayed()
    }

    /** Just started, and what was kept of the bots is still being read: a bot's page draws nothing of its chat, any other page does. */
    @Test fun aColdStartShowsNothingOfABotsChatBeforeItIsKnown() {
        service.restored.value = false
        page()
        rule.onAllNodesWithText("The plan is ready.").assertCountEquals(0)
        rule.onAllNodesWithText("Handle this bot in Orca").assertCountEquals(0)
        rule.runOnIdle { session = session?.copy(bot = null) }; rule.waitForIdle()
        assertEquals("it was the bot's when the page opened", 0, rule.onAllNodesWithText("The plan is ready.").fetchSemanticsNodes().size)
        rule.runOnIdle { service.restored.value = true }; rule.waitForIdle()
        shows(conversation = true)
    }

    @Test fun anotherComputersBotOfThatIdAndAnotherOfThatNameAreLeftAlone() {
        page()
        held(OrcaOnly(setOf(BotRef("laptop", "b-1"), BotRef("box", "b-2")))); shows(conversation = true)
    }

    @Test fun anOrdinaryAgentOfTheBotsNameIsLeftAlone() {
        session = Session("box", "side1", title = "Helper")
        service.restored.value = false
        page(); shows(conversation = true)
        held(blocked); shows(conversation = true)
        assertEquals(0, service.following)
    }

    @Test fun whatWasWrittenHereIsThereAndNothingClaimsToBeUnsentThatMayHaveArrived() {
        fun message(id: String, text: String, state: DeliveryState, to: SessionKey = key) = OutboxMessage(id, to, text, state)
        outbox = listOf(message("1", "Refused words", DeliveryState.Refused), message("2", "Uncertain words", DeliveryState.NeedsConfirmation),
            message("3", "Delivered words", DeliveryState.Sent), message("4", "Another chat's words", DeliveryState.Refused, SessionKey("laptop", "side1")))
        page(); held(blocked)
        rule.onNodeWithText("Refused words").assertExists()
        rule.onNodeWithText("Uncertain words").assertExists()
        rule.onAllNodesWithText("Not sent").assertCountEquals(1)
        rule.onAllNodesWithText("It isn't certain whether this arrived").assertCountEquals(1)
        rule.onAllNodesWithText("Delivered words").assertCountEquals(0)
        rule.onAllNodesWithText("Another chat's words").assertCountEquals(0)
        // Nothing to press but Back: no way to send, answer, open or leave for Orca.
        rule.onAllNodes(hasClickAction()).assertCountEquals(1)
    }

    private fun save(name: String) {
        rule.waitForIdle()
        val out = File(System.getProperty("persona.shots") ?: "build/bot-in-orca-shots").also { it.mkdirs() }
        File(out, "$name-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream()
            .use { rule.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it) }
    }
    private fun shot(name: String) {
        outbox = listOf(OutboxMessage("1", key, "Use the second color for the header.", DeliveryState.Refused))
        page(); held(blocked); save(name)
    }

    @Test fun everyLook() {
        shot("page")
        for (next in AppStyle.entries) for (night in listOf(false, true)) { rule.runOnIdle { style = next; dark = night }; save("page") }
        rule.runOnIdle { style = AppStyle.Glass; dark = false; outbox = emptyList(); composer.value = androidx.compose.ui.text.input.TextFieldValue("") }
        save("page-empty")
    }
    @Test @Config(qualifiers = "zh-rCN-w400dp-h900dp-xhdpi") fun inChinese() = shot("page-zh")
    @Test @Config(qualifiers = "ja-w400dp-h900dp-xhdpi") fun inJapanese() = shot("page-ja")
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi", fontScale = 1.8f) fun inLargeText() = shot("page-large-text")
}
