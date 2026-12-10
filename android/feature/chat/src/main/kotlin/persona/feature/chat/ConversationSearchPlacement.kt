package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.LocalWindowLayout
import persona.core.moduleapi.LocalUIPlacementSnapshots
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementRegion
import persona.core.moduleapi.project

private val ConversationFind = UIPlacementID("core/conversation.find")
private val ConversationHeader = UIPlacementRegion(UIPlacementRegionID("core/conversation.header"), setOf(ConversationFind))

@Composable
internal fun conversationSearchPlacement(): UIPlacementVisibility {
    val source = LocalUIPlacementSnapshots.current
    val snapshot = key(source) { source?.collectAsStateWithLifecycle()?.value }
    val form = if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact
    return remember(snapshot, form) {
        val projection = snapshot?.project(ConversationHeader, form)
        when (projection?.entries?.singleOrNull()?.visibility) {
            UIPlacementVisibility.Hidden -> UIPlacementVisibility.Hidden
            UIPlacementVisibility.Pinned -> if (projection.limit == 0) UIPlacementVisibility.More else UIPlacementVisibility.Pinned
            else -> UIPlacementVisibility.More
        }
    }
}
