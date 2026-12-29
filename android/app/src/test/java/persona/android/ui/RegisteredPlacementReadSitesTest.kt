package persona.android.ui

import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.feature.chat.ConversationHeaderAction
import java.io.File

/**
 * Every placement added for the Android conversation header / Spaces surfaces (#45619) must have a
 * real display read site, not just a settings row. The governance parity check proves declaration
 * consistency but cannot prove rendering consumption, so keep this source-level guard.
 */
class RegisteredPlacementReadSitesTest {
    private val displaySources = listOf(
        "../feature/chat/src/main/kotlin/persona/feature/chat/ChatChrome.kt",
        "../feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt",
    ).map { File(it) }

    @Test fun newlyRegisteredActionsAreReadByTheirHosts() {
        val sources = displaySources.associate { it.path to it.readText() }
        val missing = mutableListOf<String>()

        fun requireRead(reference: String) {
            val found = sources.values.any { it.contains(reference) }
            if (!found) missing += reference
        }

        SecondaryPlacementRegion.HeaderOverflow.actions.forEach { action ->
            requireRead("SecondaryAction.${action.name}")
        }
        SecondaryPlacementRegion.SpacesActions.actions.forEach { action ->
            requireRead("SecondaryAction.${action.name}")
        }
        requireRead("HeaderAction.${ConversationHeaderAction.Git.name}")
        requireRead("HeaderAction.${ConversationHeaderAction.BackgroundTasks.name}")

        assertTrue(
            "These registered settings entries have no display read site: $missing; sources=$sources",
            missing.isEmpty(),
        )
    }

    @Test fun finalBatchLeavesAreReadAtEveryDrawSite() {
        val assistant = "../feature/assistant/src/main/kotlin/persona/feature/assistant"
        val chat = "../feature/chat/src/main/kotlin/persona/feature/chat"
        val drawer = File("$assistant/SidebarDrawerHeader.kt").readText()
        // The same global-search action draws in the wide header and the merged footer, gated by one id.
        assertTrue(
            "global search must be gated in both header and footer",
            drawer.split("SecondaryAction.SidebarSearch").size - 1 >= 2,
        )
        assertTrue(drawer.contains("SecondaryAction.MainEditTags"))

        File("$chat/ComposerTrailingAction.kt").readText().let { trailing ->
            assertTrue(trailing.contains("ComposerFixedSlot.VoiceCall"))
        }
        File("$chat/ChatModes.kt").readText().let { modes ->
            assertTrue(modes.contains("ComposerFixedSlot.PermissionMode"))
            // The registered HeaderModeButton owns the hidden gate: the outer Box stays mounted while the
            // /permissions menu is open, and the button itself is removed when the placement is hidden.
            assertTrue(modes.contains("if (modeButtonShown || open) Box {"))
            assertTrue(modes.contains("if (modeButtonShown) JModeButton("))
        }
        // The stopped note keeps its baseline call-site guard; the modes block is omitted at its source when
        // hiding permission mode leaves no model/effort control.
        val screen = File("$chat/ChatScreen.kt").readText()
        assertTrue(
            "stopped note must gate canConfigureStopped on the permission placement or a model/effort switch",
            screen.contains("val canConfigureStopped = !ctx.readOnly && stoppedSession.stoppedClaudeModes &&") &&
                screen.contains("permissionModeShown && stoppedSession.canConfigureStoppedClaudeModes") &&
                screen.contains("|| canModel || canEffort"),
        )
        assertTrue(
            "stopped note must keep the baseline HeaderModeButton call site",
            screen.contains("if (stoppedSession.canConfigureStoppedClaudeModes) {") &&
                screen.contains("HeaderModeButton("),
        )
        File("$chat/ChatStatusSheet.kt").readText().let { sheet ->
            assertTrue(sheet.contains("ConversationHeaderAction.ContextDetails"))
        }
    }
}
