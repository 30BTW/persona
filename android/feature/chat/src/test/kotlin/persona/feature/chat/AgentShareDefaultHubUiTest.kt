package persona.feature.chat

import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.View
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.*
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.SessionKey
import persona.core.contracts.api.*
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.File

/** 360dp Robolectric UI tests for default hub address sharing and private-network guidance (#26768). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class AgentShareDefaultHubUiTest {
    @get:Rule val rule = createComposeRule()

    private fun captureIfRequested(name: String) {
        val dirPath = (System.getenv("PERSONA_SHARE_SHOTS_DIR") ?: System.getProperty("persona.share.shots.dir"))
            ?.takeIf { it.isNotBlank() } ?: return
        rule.waitForIdle()
        @Suppress("UNCHECKED_CAST")
        val bitmap = rule.runOnIdle {
            val global = Class.forName("android.view.WindowManagerGlobal")
            val instance = global.getMethod("getInstance").invoke(null)
            val views = global.getDeclaredField("mViews").apply { isAccessible = true }.get(instance) as List<View>
            Bitmap.createBitmap(views.first().width, views.first().height, Bitmap.Config.ARGB_8888).also { image ->
                val canvas = Canvas(image)
                views.forEach { view ->
                    val pos = IntArray(2).also { view.getLocationOnScreen(it) }
                    canvas.save()
                    canvas.translate(pos[0].toFloat(), pos[1].toFloat())
                    view.draw(canvas)
                    canvas.restore()
                }
            }
        }
        val outDir = File(dirPath).also { it.mkdirs() }
        File(outDir, "$name.png").outputStream().use { assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }

    @Test fun defaultHubSourceOpensStraightToSharingWithoutSetupStep() {
        val api = ShareModelApi().apply {
            hubUrl = "https://persona.example.com"
            publicOriginForCreate = "https://persona.example.com"
            siteResponse = SharingSite(
                origin = "https://persona.example.com",
                defaultOrigin = "https://persona.example.com",
                source = SharingSite.SOURCE_DEFAULT,
                ready = true,
                http = false,
                privateNetwork = false,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("New link").assertExists().assertIsEnabled()
        rule.onNodeWithTag("agent-share-site-setup").assertDoesNotExist()
        captureIfRequested("share-sheet-default-ready-light-360dp")
    }

    @Test fun privateNetworkWithPublicProxyShowsOneClickAndManualDisabledReasonLight() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(
                origin = "",
                defaultOrigin = "",
                source = "",
                ready = false,
                http = false,
                privateNetwork = true,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("Sharing needs an internet address").assertExists()
        rule.onNodeWithText("https://proxy.example.com").assertExists()
        rule.onNodeWithText("Use this address").assertExists().assertIsEnabled()
        rule.onNodeWithText("Use another address").assertExists()
        rule.onNodeWithText("New link").assertDoesNotExist()
        captureIfRequested("share-sheet-private-oneclick-light-360dp")

        // Switching to manual entry shows disabled Save with clear missing-input reason, then maps site_private_address.
        rule.onNodeWithTag("agent-share-site-use-other").performClick()
        rule.onNodeWithTag("agent-share-site-save").assertIsNotEnabled()
        rule.onNodeWithText("Enter an internet address to save.").assertExists()
        val lanHost = listOf(192, 168, 1, 5).joinToString(".")
        api.setSiteError = AgentShareFailure("site_private_address", 400)
        rule.onNode(hasSetTextAction()).performTextInput("http://$lanHost")
        rule.onNodeWithTag("agent-share-site-save").assertIsEnabled().performClick()
        rule.onNodeWithText("Private or local network addresses", substring = true).assertExists()

        // Returning to current address and tapping "Use this address" unlocks sharing immediately.
        api.setSiteError = null
        rule.onNodeWithTag("agent-share-site-back-current").performClick()
        rule.onNodeWithTag("agent-share-site-use-current").performClick()
        assertEquals("https://proxy.example.com", api.savedOrigins.last())
        rule.onNodeWithText("New link").assertExists().assertIsEnabled()
    }

    @Test fun privateNetworkWithPublicProxyRendersCleanlyInDarkMode() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(
                origin = "",
                defaultOrigin = "",
                source = "",
                ready = false,
                http = false,
                privateNetwork = true,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = true, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
                }
            }
        }
        rule.onNodeWithText("Sharing needs an internet address").assertExists()
        rule.onNodeWithText("Use this address").assertExists().assertIsEnabled()
        captureIfRequested("share-sheet-private-oneclick-dark-360dp")
    }

    @Test fun unreadyViewerWithOriginAndCanEditTrueShowsUnreadyState() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            siteResponse = SharingSite(
                origin = "https://persona.example.com",
                defaultOrigin = "https://persona.example.com",
                source = SharingSite.SOURCE_DEFAULT,
                ready = false,
                http = false,
                privateNetwork = false,
                canEdit = true,
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithTag("agent-share-site-unready").assertExists()
        rule.onNodeWithText("Sharing pages aren't installed yet").assertExists()
        rule.onNodeWithText("New link").assertDoesNotExist()
    }

    @Test fun privateNetworkOnlyModeExplainsSharingIsOff() {
        val lanHost = listOf(10, 0, 0, 5).joinToString(".")
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "http://$lanHost:8080"
            siteResponse = SharingSite(
                origin = "",
                source = "",
                ready = false,
                privateNetwork = true,
                canEdit = false,
                reason = "private_network",
            )
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithTag("agent-share-site-private-off").assertExists()
        rule.onNodeWithText("Sharing links are off").assertExists()
        rule.onNodeWithText("only works on your private network", substring = true).assertExists()
    }

    @Config(qualifiers = "zh-w360dp-h780dp-xhdpi")
    @Test fun localizedChinesePrivateNetworkGuidanceRendersCleanly() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(origin = "", ready = false, privateNetwork = true, canEdit = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithText("分享需要可从公网访问的地址").assertExists()
        rule.onNodeWithText("使用这个地址").assertExists()
        rule.onNodeWithText("使用其他地址").assertExists()
    }

    @Config(qualifiers = "ja-w360dp-h780dp-xhdpi")
    @Test fun localizedJapanesePrivateNetworkGuidanceRendersCleanly() {
        val api = ShareModelApi().apply {
            liveShares = emptyList()
            hubUrl = "https://proxy.example.com"
            siteResponse = SharingSite(origin = "", ready = false, privateNetwork = true, canEdit = true)
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AgentShareSheet(SessionKey("synthetic-machine", "synthetic-session"), remember { api }, {})
            }
        }
        rule.onNodeWithText("共有にはインターネットから開けるアドレスが必要です").assertExists()
        rule.onNodeWithText("このアドレスを使う").assertExists()
        rule.onNodeWithText("別のアドレスを使う").assertExists()
    }
}
