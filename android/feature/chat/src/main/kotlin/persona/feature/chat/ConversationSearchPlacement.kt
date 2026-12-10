package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.LocalWindowLayout
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementRegion
import persona.core.moduleapi.project
import persona.core.moduleapi.visibilityTarget

private val ConversationFind = UIPlacementID("core/conversation.find")
private val ConversationHeader = UIPlacementRegion(UIPlacementRegionID("core/conversation.header"), setOf(ConversationFind))

data class ConversationSearchVisibility(val choice: UIPlacementVisibility, val effective: UIPlacementVisibility)

/** Settings and chat use the same native registration and fallback. */
object ConversationSearchPlacement {
    fun visibility(snapshot: UIPlacementSnapshot?, form: UIPlacementFormFactor): ConversationSearchVisibility {
        val projection = snapshot?.project(ConversationHeader, form)
        val choice = projection?.entries?.singleOrNull()?.visibility ?: UIPlacementVisibility.More
        val effective = if (choice == UIPlacementVisibility.Pinned && projection?.limit == 0) UIPlacementVisibility.More else choice
        return ConversationSearchVisibility(choice, effective)
    }

    fun target(snapshot: UIPlacementSnapshot?, form: UIPlacementFormFactor) =
        snapshot?.visibilityTarget(ConversationHeader, form, ConversationFind)
}

@Composable
internal fun conversationSearchPlacement(): UIPlacementVisibility {
    val source = LocalUIPlacementState.current
    val snapshot = key(source) { source?.collectAsStateWithLifecycle()?.value?.snapshot }
    val form = if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact
    return remember(snapshot, form) { ConversationSearchPlacement.visibility(snapshot, form).effective }
}
