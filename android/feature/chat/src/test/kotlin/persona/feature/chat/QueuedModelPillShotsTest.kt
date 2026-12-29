package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.QueuedModel
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.LauncherModels
import persona.core.designsystem.AppStyle
import persona.core.designsystem.ModelPillWidth
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

/**
 * Light and dark renders of the queued model change while an Agent works: the old hub's busy panel beside the pending
 * and failed banners with their cancel hint, at 320dp and 360dp narrow widths, including a long model name. Images
 * assert the real Compose tree (window width, drawn pixels, dark vs light contrast, the hint is not a control) and
 * export PNGs to `build/queued-model-shots/` for review; PNGs are never committed.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h900dp-xhdpi")
class QueuedModelPillShotsTest {
    @get:Rule val rule = createComposeRule()

    private val longLabel = "Claude Opus 5.5 Extended Thinking Preview With A Very Long Model Name"
    private val models = listOf(
        AgentModel("opus", "Opus 5.5", resolved = "claude-opus-5-5", isDefault = true, efforts = listOf("low", "high"),
            defaultEffort = "high"),
        AgentModel("sonnet", "Sonnet 4.5", resolved = "claude-sonnet-4-5", efforts = listOf("low", "high"),
            defaultEffort = "high"),
        AgentModel("haiku", "Haiku 4.5", resolved = "claude-haiku-4-5"),
        AgentModel("opus-long", longLabel, resolved = "claude-opus-5-5-long", efforts = listOf("low", "xhigh"),
            defaultEffort = "xhigh"),
    )

    private val actions = object : ChatActions {
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
    }

    private val creation = object : AgentCreationService {
        override val scope = "test"
        override suspend fun launchers(machineId: String) = listOf(AgentLauncher("example"))
        override suspend fun directories(machineId: String, path: String) = AgentDirectories(path)
        override suspend fun start(request: AgentStartRequest, operationId: String) = AgentStartResult.Unknown
        override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) =
            LauncherModels("claude", models)
    }

    private fun working(queues: Boolean, pending: QueuedModel?) = Session(
        machineId = "box", sessionId = "s1", agent = "claude", launcher = "example", model = "claude-opus-5-5",
        effort = "high", status = "working", state = "working", paneId = "p1", rev = 7,
        capabilities = SessionCapabilities(read = true, send = true, model = true, modelQueue = queues),
        pendingModel = pending,
    )

    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/queued-model-shots").also { it.mkdirs() }

    private fun settle() {
        rule.waitForIdle()
        repeat(4) { rule.mainClock.advanceTimeByFrame(); rule.waitForIdle() }
    }

    private fun save(bitmap: Bitmap, name: String) {
        File(out(), name).outputStream().use { assertTrue("save $name", bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }

    private fun assertBitmap(bitmap: Bitmap, expectedWidth: Int, where: String) {
        assertEquals("$where width", expectedWidth, bitmap.width)
        assertTrue("$where height", bitmap.height > 0)
        val colors = HashSet<Int>()
        val stepX = maxOf(1, bitmap.width / 80)
        val stepY = maxOf(1, bitmap.height / 80)
        var y = 0
        while (y < bitmap.height) {
            var x = 0
            while (x < bitmap.width) {
                colors += bitmap.getPixel(x, y)
                x += stepX
            }
            y += stepY
        }
        assertTrue("$where has drawn content (${colors.size} colors)", colors.size >= 4)
    }

    private fun luminance(bitmap: Bitmap): Double {
        var sum = 0.0
        var count = 0
        val stepX = maxOf(1, bitmap.width / 60)
        val stepY = maxOf(1, bitmap.height / 60)
        var y = 0
        while (y < bitmap.height) {
            var x = 0
            while (x < bitmap.width) {
                val pixel = bitmap.getPixel(x, y)
                sum += 0.299 * ((pixel shr 16) and 0xff) + 0.587 * ((pixel shr 8) and 0xff) + 0.114 * (pixel and 0xff)
                count++
                x += stepX
            }
            y += stepY
        }
        return sum / maxOf(1, count)
    }

    private fun assertLightAndDarkDiffer(light: Bitmap, dark: Bitmap, where: String) {
        assertEquals("$where width", light.width, dark.width)
        assertEquals("$where height", light.height, dark.height)
        var differing = 0
        var samples = 0
        val stepX = maxOf(1, light.width / 60)
        val stepY = maxOf(1, light.height / 60)
        var y = 0
        while (y < light.height) {
            var x = 0
            while (x < light.width) {
                if (light.getPixel(x, y) != dark.getPixel(x, y)) differing++
                samples++
                x += stepX
            }
            y += stepY
        }
        assertTrue("$where light and dark differ ($differing/$samples)", differing > samples / 10)
        assertTrue("$where dark is darker (light=${luminance(light)}, dark=${luminance(dark)})",
            luminance(dark) < luminance(light) - 5.0)
    }

    /**
     * Renders [session] in light then dark at [expectedWidth] pixels: captures the pill, opens the panel, checks the
     * banner tag and [expectedTexts] inside the dialog and the cancel hint, and writes the PNGs.
     */
    private fun render(
        session: Session,
        expectedWidth: Int,
        name: String,
        waitText: String,
        bannerTag: String?,
        expectedTexts: List<String>,
        expectHint: Boolean = true,
        longText: String? = null,
    ) {
        var dark by mutableStateOf(false)
        var round by mutableIntStateOf(0)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                val scope = rememberCoroutineScope()
                val resources = LocalResources.current
                val chrome = remember { ChatChromeState(resources, actions, scope, {}, {}) }
                key(round) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("pill-shot").padding(Tokens.Space.l)) {
                        AgentModelPill(session, chrome, creation, online = true, width = ModelPillWidth.Wide,
                            onSwitch = {}, onOverlay = {})
                    }
                }
            }
        }
        val panels = mutableMapOf<Boolean, Bitmap>()
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night; round++ }
            rule.waitUntil(10_000) {
                rule.onAllNodesWithText(waitText, substring = true, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()
            }
            settle()
            val look = if (night) "dark" else "light"
            val pill = rule.onNodeWithTag("pill-shot").captureToImage().asAndroidBitmap()
            assertBitmap(pill, expectedWidth, "$name $look pill")
            save(pill, "$name-pill-${expectedWidth / 2}dp-$look.png")

            rule.onNodeWithTag("model-pill").performClick()
            if (bannerTag != null) {
                rule.waitUntil(10_000) {
                    rule.onAllNodesWithTag(bannerTag, useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()
                }
            } else {
                rule.waitUntil(10_000) {
                    rule.onAllNodes(hasText(expectedTexts.first(), substring = true) and hasAnyAncestor(isDialog()),
                        useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty()
                }
            }
            settle()
            for (text in expectedTexts) {
                assertTrue("$name $look shows \"$text\"",
                    rule.onAllNodes(hasText(text, substring = true) and hasAnyAncestor(isDialog()), useUnmergedTree = true)
                        .fetchSemanticsNodes().isNotEmpty())
            }
            if (expectHint) {
                val hint = rule.onNodeWithTag("model-panel-queued-cancel-hint", useUnmergedTree = true)
                hint.assertIsDisplayed()
                assertFalse("$name $look hint is not a button", hint.fetchSemanticsNode().config.contains(SemanticsActions.OnClick))
                assertTrue("$name $look hint text",
                    rule.onAllNodesWithText("Pick the running model to cancel.", useUnmergedTree = true).fetchSemanticsNodes().isNotEmpty())
            } else {
                assertTrue("$name $look has no queued hint",
                    rule.onAllNodesWithTag("model-panel-queued-cancel-hint", useUnmergedTree = true).fetchSemanticsNodes().isEmpty())
            }
            val dialog = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
            assertBitmap(dialog, expectedWidth, "$name $look panel")
            if (longText != null) {
                val bounds = rule.onNode(hasText(expectedTexts.first()) and hasAnyAncestor(isDialog()), useUnmergedTree = true)
                    .assertIsDisplayed().fetchSemanticsNode().boundsInRoot
                assertTrue("$name $look long text width ${bounds.width} fits in $expectedWidth", bounds.width <= expectedWidth)
                assertTrue("$name $look long text starts inside the panel (${bounds.left})", bounds.left >= 0f)
                assertTrue("$name $look long text ends inside the panel (${bounds.right})", bounds.right <= expectedWidth + 0.5f)
                assertTrue("$name $look long text wraps (height=${bounds.height})", bounds.height > 40f)
            }
            save(dialog, "$name-panel-${expectedWidth / 2}dp-$look.png")
            panels[night] = dialog
        }
        assertLightAndDarkDiffer(panels.getValue(false), panels.getValue(true), name)
    }

    private fun beforeAt(expectedWidth: Int) {
        render(working(queues = false, pending = null), expectedWidth, "before-busy", waitText = "Opus 5.5",
            bannerTag = null, expectedTexts = listOf("The agent is working. Switch the model after this turn ends"),
            expectHint = false)
    }

    private fun pendingAt(expectedWidth: Int) {
        val pending = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z")
        render(working(queues = true, pending = pending), expectedWidth, "after-pending", waitText = "Sonnet 4.5",
            bannerTag = "model-panel-queued-pending",
            expectedTexts = listOf("After this reply: Sonnet 4.5 \u00B7 Low"))
    }

    private fun errorAt(expectedWidth: Int) {
        val failed = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z", error = "model unavailable")
        render(working(queues = true, pending = failed), expectedWidth, "after-error", waitText = "Opus 5.5",
            bannerTag = "model-panel-queued-failed",
            expectedTexts = listOf("Couldn't switch to Sonnet 4.5 \u00B7 Low; still using Opus 5.5"))
    }

    private fun longPendingAt(expectedWidth: Int) {
        val pending = QueuedModel("opus-long", "xhigh", "2026-12-29T10:00:00Z")
        render(working(queues = true, pending = pending), expectedWidth, "after-long-pending", waitText = "Extended Thinking",
            bannerTag = "model-panel-queued-pending",
            expectedTexts = listOf("After this reply: $longLabel \u00B7 Very high"), longText = longLabel)
    }

    private fun longErrorAt(expectedWidth: Int) {
        val failed = QueuedModel("opus-long", "xhigh", "2026-12-29T10:00:00Z", error = "model unavailable")
        render(working(queues = true, pending = failed), expectedWidth, "after-long-error", waitText = "Opus 5.5",
            bannerTag = "model-panel-queued-failed",
            expectedTexts = listOf("Couldn't switch to $longLabel \u00B7 Very high; still using Opus 5.5"), longText = longLabel)
    }

    @Test @Config(qualifiers = "en-w320dp-h900dp-xhdpi") fun oldHubBusyBeforeAt320() = beforeAt(640)
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi") fun oldHubBusyBeforeAt360() = beforeAt(720)
    @Test @Config(qualifiers = "en-w320dp-h900dp-xhdpi") fun pendingBannerAt320() = pendingAt(640)
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi") fun pendingBannerAt360() = pendingAt(720)
    @Test @Config(qualifiers = "en-w320dp-h900dp-xhdpi") fun errorBannerAt320() = errorAt(640)
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi") fun errorBannerAt360() = errorAt(720)
    @Test @Config(qualifiers = "en-w320dp-h900dp-xhdpi") fun longPendingNameAt320() = longPendingAt(640)
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi") fun longPendingNameAt360() = longPendingAt(720)
    @Test @Config(qualifiers = "en-w320dp-h900dp-xhdpi") fun longErrorNameAt320() = longErrorAt(640)
    @Test @Config(qualifiers = "en-w360dp-h900dp-xhdpi") fun longErrorNameAt360() = longErrorAt(720)
}
