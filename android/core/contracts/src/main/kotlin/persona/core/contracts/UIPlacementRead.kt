package persona.core.contracts

import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation

const val UIPlacementsFeature = "ui_placements_v1"

data class UIPlacementsChangedEvent(val invalidation: UIPlacementInvalidation) : ServerEvent

/** The accepted layout defines preferences. The recommendation only supplies current availability to the reader. */
data class UIPlacementSnapshot(
    val layout: UIPlacementLayout,
    val recommendation: UIPlacementRecommendation,
)
