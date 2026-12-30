package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.moduleapi.LocalUIPlacementState

/**
 * A bot's chat (docs/android/android.md "A bot's chats"): its header beside an ordinary Agent's, the notice of a new main
 * chat, and the picker, folded, open and after a start without an answer. Invented bots alone. PNGs in `build/bot-chats-shots/`.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class BotChatsShotsTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-12-30T09:00:00Z")
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)

    private fun save(name: String) {
        rule.waitForIdle()
        val out = File(System.getProperty("persona.shots") ?: "build/bot-chats-shots").also { it.mkdirs() }
        repeat(4) { rule.mainClock.advanceTimeByFrame(); rule.waitForIdle() }
        val sheet = rule.onAllNodes(isDialog()).fetchSemanticsNodes().isNotEmpty()
        val image = (if (sheet) rule.onNode(isDialog()) else rule.onRoot()).captureToImage().asAndroidBitmap()
        File(out, "$name-${style.name.lowercase()}-${if (dark) "dark" else "light"}.png").outputStream().use { image.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun everyLook(name: String) {
        for (next in AppStyle.entries) for (night in listOf(false, true)) { rule.runOnIdle { style = next; dark = night }; save(name) }
    }

    private fun show(content: @Composable () -> Unit) = rule.setContent {
        PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
            // Each look mounts anew: a sheet keeps the first frame of the look before it.
            key(style, dark) { CompositionLocalProvider(LocalUIPlacementState provides remember { botChatsLayout() }) { content() } }
        }
    }

    private fun session(id: String, title: String, bot: SessionBot?, state: String = "idle") =
        Session("box", id, title = title, agent = "claude", status = if (state == "needs_you") "blocked" else "idle", state = state, bot = bot)

    @Test fun headersAndTheNoticeOfANewMainChat() {
        val bot = SessionBot("b-1", "Release helper")
        val sessions = listOf(session("login", "Fix the login form", null), session("home1", "Release helper", bot.copy(home = true)),
            session("side1", "Blank login page", bot, "needs_you"), session("old1", "Home", bot))
        show {
            val scope = rememberCoroutineScope()
            val resources = LocalResources.current
            val chrome = remember { ChatChromeState(resources, null, scope, {}, {}) }
            Column(Modifier.fillMaxSize().background(PersonaTheme.palette.background), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                for (session in sessions) ChatHeader(session, Machine("box", "MacBook", online = true), sessions, chrome, null, false,
                    onBack = {}, onOpenSession = {}, onConnectionDetails = {}, onOverlay = {})
                BotMainChatNotice("Release helper", ChatBot(null, SessionKey("box", "home2"))) {}
                BotMainChatNotice("Release helper", ChatBot(null, null, answersFor = SessionKey("box", "home2"))) {}
            }
        }
        everyLook("bot-header")
    }

    private fun picker(chats: FakeBotChats) = show {
        BotChatsSheet(helper.copy(name = "Release helper"), requireNotNull(helper.target), chats, SessionKey("box", "home1"), online = true, onDismiss = {}, onOpen = {}, now = now)
    }

    @Test fun theListInEveryStyle() { picker(FakeBotChats(helperChats(now))); everyLook("bot-chats") }

    @Test fun openGroupsAndAStartWithoutAnAnswer() {
        picker(FakeBotChats(helperChats(now)).apply { failure = Refused(502) })
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night }
            rule.waitForIdle()
            // The groups stay as they were chosen; the start is asked for again in each look.
            for (group in listOf("Automatic runs", "Closed", if (night) "Try the new chat again" else "New chat")) {
                rule.onNode(hasText(group) and hasClickAction()).performClick(); rule.waitForIdle()
            }
            save("bot-chats-open")
        }
    }

    @Test fun aComputerThatStartsNoChats() { picker(FakeBotChats(helperChats(now), canCreate = false)); save("bot-chats-read-only") }

    @Test @Config(qualifiers = "zh-rCN-w400dp-h900dp-xhdpi") fun chinese() { picker(FakeBotChats(helperChats(now))); save("bot-chats-zh") }
    @Test @Config(qualifiers = "ja-w400dp-h900dp-xhdpi") fun japanese() { picker(FakeBotChats(helperChats(now))); save("bot-chats-ja") }
    @Test @Config(qualifiers = "en-w360dp-h1100dp-xhdpi", fontScale = 1.8f) fun largeText() { picker(FakeBotChats(helperChats(now))); save("bot-chats-large-text") }
}
