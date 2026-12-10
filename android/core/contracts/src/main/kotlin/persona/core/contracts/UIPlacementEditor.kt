package persona.core.contracts

import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementConfirmation
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementOp
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVisibility

enum class UIPlacementAccess { Loading, Ready, Saving, Unsupported, ReadOnly, Unavailable }

data class UIPlacementEditorState(
    val snapshot: UIPlacementSnapshot? = null,
    val access: UIPlacementAccess = UIPlacementAccess.Unavailable,
)

enum class UIPlacementEditResult { Saved, Conflict, Unavailable, Failed }

interface UIPlacementEditor {
    val state: StateFlow<UIPlacementEditorState>
    fun refresh()
    suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementVisibilityEdit): UIPlacementEditResult
}

/** One visibility choice, or a reset when [visibility] is null. A choice may also confirm a new native binding. */
data class UIPlacementVisibilityEdit(
    val target: UIPlacementTarget,
    val visibility: UIPlacementVisibility?,
    val adoptBinding: Boolean = false,
) {
    init {
        require(visibility !is UIPlacementVisibility.Unknown)
    }

    fun patch(preview: UIPlacementSnapshot): UIPlacementPatch {
        val operations: List<UIPlacementOp> = if (visibility == null) {
            listOf(UIPlacementClearOverride(target = target, leaf = UIPlacementLeaf.Visibility))
        } else {
            buildList {
                if (adoptBinding) add(UIPlacementAdoptRecommendation(
                    revision = preview.layout.revision,
                    recommendationDigest = preview.recommendation.digest,
                    confirmed = listOf(UIPlacementConfirmation(target, UIPlacementLeaf.Binding)),
                ))
                add(UIPlacementSetVisibility(target = target, visibility = visibility))
            }
        }
        return UIPlacementPatch(preview.layout.owner, preview.layout.revision, operations)
    }
}
