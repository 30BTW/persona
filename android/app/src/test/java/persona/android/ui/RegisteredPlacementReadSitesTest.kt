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
}
