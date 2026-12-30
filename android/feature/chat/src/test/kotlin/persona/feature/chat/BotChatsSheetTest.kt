package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.StateRestorationTester
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.IOException
import java.time.Instant
import kotlinx.coroutines.CompletableDeferred
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.contracts.api.BotChat
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.moduleapi.LocalUIPlacementState

/** The picker of one bot's chats: each opens itself, and one tap on New chat is one chat whatever goes wrong. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp")
class BotChatsSheetTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-12-30T09:00:00Z")
    private val chats = FakeBotChats(helperChats(now))
    private var online by mutableStateOf(true)
    private var shown by mutableStateOf(true)
    private var bot by mutableStateOf(helper)
    private val layout = botChatsLayout()
    private val opened = mutableListOf<SessionKey>()
    private val tester by lazy { StateRestorationTester(rule) }

    private fun show(current: String = "home1") {
        tester.setContent {
            PersonaTheme(reduceMotion = true) { CompositionLocalProvider(LocalUIPlacementState provides layout) {
                if (shown) BotChatsSheet(bot, requireNotNull(bot.target), chats, SessionKey("box", current), online,
                    onDismiss = { shown = false }, onOpen = { chat -> opened += chat; shown = false }, now = now)
            } }
        }
        rule.waitForIdle()
    }

    private fun row(text: String) = rule.onNode(hasText(text) and hasClickAction())
    private fun tap(text: String) { row(text).performClick(); rule.waitForIdle() }
    private fun gone(text: String) = rule.onNodeWithText(text).assertDoesNotExist()

    @Test fun theMainChatAndTheOthersAreListedAndTheRestIsFolded() {
        show()
        rule.onNodeWithText("Helper's chats").assertIsDisplayed()
        row("Main chat").assertIsDisplayed().assertIsSelected()
        rule.onNodeWithText("Needs you · Choose a color?", useUnmergedTree = true).assertExists()
        for (folded in listOf("Look around", "Tidy up", "Sketch", "Old notes")) gone(folded)
        tap("Automatic runs"); row("Look around").assertIsDisplayed()
        tap("Closed")
        rule.onNodeWithText("Open it in Orca", useUnmergedTree = true).assertExists()
        row("Old notes").assertIsNotEnabled()
        tester.emulateSavedInstanceStateRestore()
        rule.waitForIdle()
        row("Look around").assertExists()
    }

    @Test fun aTapOpensThatVeryChatAndTheOneOnScreenOnlyClosesTheSheet() {
        show()
        tap("Paint")
        assertEquals(listOf(SessionKey("box", "side1")), opened)
        rule.runOnIdle { shown = true }
        tap("Automatic runs"); tap("Look around")
        assertEquals("a run is a page of its own, not its main chat's", SessionKey("box", "run1"), opened.last())
        rule.runOnIdle { shown = true }
        tap("Closed"); tap("Sketch")
        assertEquals(SessionKey("box", "opened-c6"), opened.last())
        assertEquals("only the closed one was asked of the computer", listOf("c6"), chats.opened)
        rule.runOnIdle { shown = true }
        tap("Main chat")
        assertEquals(3, opened.size)
        assertFalse(shown)
    }

    @Test fun aClosedChatThatWillNotOpenSaysSoAndLeavesThePage() {
        chats.failure = Refused(502)
        show()
        tap("Closed"); tap("Sketch")
        assertEquals(emptyList<Any>(), opened)
        rule.onNodeWithText("Retry").assertIsDisplayed()
        row("Paint").assertIsEnabled()
    }

    @Test fun twoTapsOnNewChatAreOneChat() {
        chats.gate = CompletableDeferred()
        show()
        rule.onNodeWithText("New chat").performClick()
        rule.waitForIdle()
        row("Paint").assertIsNotEnabled()
        repeat(2) { val _ = runCatching { rule.onNodeWithText("New chat").performClick() } }
        rule.runOnIdle { chats.gate!!.complete(Unit) }
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "made-1")), opened)
        assertEquals(1, chats.creates)
        assertFalse("the page has it: the next one is another chat", chats.pending)
    }

    @Test fun aLostAnswerIsTriedAgainAsTheSameChat() {
        chats.failure = IOException("dropped")
        show()
        tap("New chat")
        rule.onNodeWithText("The new chat isn't confirmed yet. Trying again finishes that one and never starts a second.").assertIsDisplayed()
        // Closing the sheet forgets nothing.
        rule.runOnIdle { shown = false }; rule.waitForIdle()
        rule.runOnIdle { chats.failure = null; shown = true }; rule.waitForIdle()
        tap("Try the new chat again")
        assertEquals(listOf(SessionKey("box", "made-1")), opened)
        assertEquals(1, chats.started)
    }

    @Test fun whatTheHubCannotTellIsLeftToTheUser() {
        chats.failure = Refused(409, "bot_chat_unresolved")
        show()
        val before = chats.lists
        tap("New chat")
        assertEquals("the list is read again to look at", before + 1, chats.lists)
        rule.onNodeWithText("It isn't clear whether the new chat was started. Look for it in the list before you start another.").assertIsDisplayed()
        assertEquals("nothing starts by itself", 1, chats.creates)
        chats.failure = null
        // Neither coming back later nor a rotation tries that one again.
        rule.runOnIdle { shown = false }; rule.waitForIdle()
        rule.runOnIdle { shown = true }; rule.waitForIdle()
        tester.emulateSavedInstanceStateRestore(); rule.waitForIdle()
        gone("Try the new chat again")
        assertEquals(1, chats.creates)
        tap("Start another")
        assertEquals(listOf(SessionKey("box", "made-2")), opened)
    }

    @Test fun noFailureShowsWhatTheHubSaidToItself() {
        val raw = "rpc: connection closed (bot_chat_unavailable)"
        chats.failure = HubFailure(HubError.Server, raw, status = 502, code = "bot_chat_unavailable")
        show()
        tap("Closed"); tap("Sketch")
        rule.onNodeWithText("Retry").assertIsDisplayed()
        rule.onNodeWithText(raw, substring = true).assertDoesNotExist()
        rule.onNodeWithText("bot_chat", substring = true).assertDoesNotExist()
        tap("New chat")
        rule.onNodeWithText("Try the new chat again").assertIsDisplayed()
        rule.onNodeWithText("rpc", substring = true).assertDoesNotExist()
    }

    @Test fun aRefusalIsNoStartToFinish() {
        chats.failure = Refused(403, "forbidden")
        show()
        tap("New chat")
        rule.onNodeWithText("Retry").assertIsDisplayed()
        rule.onNodeWithText("New chat").assertIsEnabled()
        assertEquals(emptyList<Any>(), opened)
    }

    @Test fun aRefusalAfterALostAnswerLeavesTheSameStartToTheUser() {
        chats.failure = IOException("dropped")
        show()
        val before = chats.lists
        tap("New chat")
        assertEquals("the list is read again: the chat may be in it", before + 1, chats.lists)
        chats.failure = Refused(404)
        tap("Try the new chat again")
        gone("New chat")
        rule.onNodeWithText("The new chat isn't confirmed yet. Trying again finishes that one and never starts a second.").assertIsDisplayed()
        // Its permission is taken for a while: nothing to tap, and nothing asked for by itself, not after a restart either.
        chats.canCreate = false
        rule.runOnIdle { online = false }; rule.waitForIdle(); rule.runOnIdle { online = true }; rule.waitForIdle()
        gone("Try the new chat again")
        tester.emulateSavedInstanceStateRestore(); rule.waitForIdle()
        chats.canCreate = true; chats.failure = null
        rule.runOnIdle { online = false }; rule.waitForIdle(); rule.runOnIdle { online = true }; rule.waitForIdle()
        assertEquals("only the two taps asked", 2, chats.creates)
        tap("Try the new chat again")
        assertEquals(listOf(SessionKey("box", "made-1")), opened)
        assertEquals(1, chats.started)
    }

    @Test fun pickingItFromTheListSettlesAnUnclearStart() {
        chats.failure = Refused(409, "bot_chat_unresolved")
        show()
        tap("New chat")
        chats.failure = null
        tap("Compare the two sources and list every difference")
        assertEquals(SessionKey("box", "side2"), opened.single())
        assertFalse(chats.unresolved)
    }

    @Test fun aRotationWhileItStartsLosesNothingAndRepeatsNothing() {
        chats.gate = CompletableDeferred()
        show()
        rule.onNodeWithText("New chat").performClick()
        rule.waitForIdle()
        tester.emulateSavedInstanceStateRestore()
        rule.waitForIdle()
        rule.runOnIdle { chats.gate!!.complete(Unit) }
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "made-1")), opened)
        assertEquals(1, chats.started)
    }

    @Test fun aStartKeptOverARestartIsNotMadeWhereTheHubNoLongerOffersOne() {
        online = false
        show()
        rule.runOnIdle { online = true }; rule.waitForIdle()
        chats.gate = CompletableDeferred()
        chats.failure = Refused(502)
        row("New chat").performClick(); rule.waitForIdle()
        // The app comes back to a hub that is read-only for it: the list is read, and nothing more is asked for.
        chats.canCreate = false
        tester.emulateSavedInstanceStateRestore(); rule.waitForIdle()
        rule.runOnIdle { chats.gate!!.complete(Unit) }; rule.waitForIdle()
        assertEquals("only the tap asked", 1, chats.creates)
        assertEquals(emptyList<Any>(), opened)
        gone("New chat")
        rule.onNodeWithText("Start new chats with this bot in Orca.").assertIsDisplayed()
    }

    @Test fun anAnswerAfterThePickerWasLeftMovesNobody() {
        chats.gate = CompletableDeferred()
        show()
        tap("Closed"); row("Sketch").performScrollTo().performClick(); rule.waitForIdle()
        rule.runOnIdle { shown = false }; rule.waitForIdle()
        rule.runOnIdle { chats.gate!!.complete(Unit) }; rule.waitForIdle()
        assertEquals("the chat that was being opened", emptyList<Any>(), opened)
        chats.gate = CompletableDeferred()
        rule.runOnIdle { shown = true }; rule.waitForIdle()
        row("New chat").performClick(); rule.waitForIdle()
        rule.runOnIdle { shown = false }; rule.waitForIdle()
        rule.runOnIdle { chats.gate!!.complete(Unit) }; rule.waitForIdle()
        assertEquals("the chat that was being started", emptyList<Any>(), opened)
        // It is still that start: coming back finishes it.
        rule.runOnIdle { chats.gate = null; shown = true }; rule.waitForIdle()
        tap("Try the new chat again")
        assertEquals(listOf(SessionKey("box", "made-1")), opened)
        assertEquals(1, chats.started)
    }

    @Test fun offlineNothingStartsAndTheListIsReadAgainOnceBack() {
        show()
        rule.runOnIdle { online = false }; rule.waitForIdle()
        rule.onNodeWithText("New chat").assertIsNotEnabled()
        row("Paint").assertIsEnabled()
        tap("Closed"); row("Sketch").performScrollTo().assertIsNotEnabled()
        // The hub came back as one that offers no new chats.
        val before = chats.lists
        rule.runOnIdle { chats.canCreate = false; online = true }; rule.waitForIdle()
        assertTrue(chats.lists > before)
        gone("New chat")
        rule.onNodeWithText("Start new chats with this bot in Orca.").assertIsDisplayed()
    }

    @Test fun openedOfflineItSaysWhyAndAFailedReadCanBeRetried() {
        online = false
        show()
        rule.onNodeWithText("You're offline. This bot's chats show again once you're connected.").assertIsDisplayed()
        gone("New chat")
        chats.listFailure = Refused(502)
        rule.runOnIdle { online = true }; rule.waitForIdle()
        chats.listFailure = null
        tap("Retry")
        row("Paint").assertIsEnabled()
    }

    @Test fun aChatTheHubHasJustLearnedOfIsThereAMomentLater() {
        chats.chats = listOf(BotChat("c1", "home1", home = true), BotChat("c9"))
        rule.mainClock.autoAdvance = false
        show()
        rule.mainClock.advanceTimeBy(500)
        rule.onNodeWithText("Getting ready…", useUnmergedTree = true).assertExists()
        // Two looks later it is still not there, which must not end the looking.
        rule.mainClock.advanceTimeBy(6_500)
        assertEquals(3, chats.lists)
        chats.chats = listOf(BotChat("c1", "home1", home = true), BotChat("c9", "new9", "Budget"))
        rule.mainClock.advanceTimeBy(4_000)
        row("Budget").assertIsEnabled()
        assertEquals("it was never asked to open", emptyList<String>(), chats.opened)
        val found = chats.lists
        rule.mainClock.advanceTimeBy(30_000)
        assertEquals("nothing is read on once it is there", found, chats.lists)
    }

    @Test fun aChatWithoutANameIsANewOrAnEarlierOne() {
        chats.chats = listOf(BotChat("c1", "home1", home = true), BotChat("c2", "side1"), BotChat("c3", "old1", closed = true), BotChat("c4", "old2", "Home", closed = true))
        show()
        assertEquals("the chat, and the row that starts one", 2, rule.onAllNodes(hasText("New chat") and hasClickAction()).fetchSemanticsNodes().size)
        tap("Closed")
        row("Earlier chat").performScrollTo().assertIsEnabled()
        row("Home").performScrollTo().assertIsEnabled()
    }

    @Test fun hidingTheEntryElsewhereTakesNewChatWithIt() {
        show()
        rule.runOnIdle { layout.value = botChatsLayout(UIPlacementVisibility.Hidden).value }
        rule.waitForIdle()
        gone("New chat")
        row("Paint").assertIsEnabled()
    }

    @Test fun aBotWithNoChatsSaysSo() {
        chats.chats = emptyList()
        show()
        rule.onNodeWithText("No chats yet").assertIsDisplayed()
        rule.onNodeWithText("New chat").assertIsEnabled()
    }
}
