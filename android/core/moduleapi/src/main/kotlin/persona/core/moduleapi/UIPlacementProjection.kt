package persona.core.moduleapi

import androidx.compose.runtime.compositionLocalOf
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVariantID
import persona.core.contracts.generated.UIPlacementVisibility

/** A real Android region and the entries and variants its native host implements. */
data class UIPlacementRegion(
    val id: UIPlacementRegionID,
    val entries: Set<UIPlacementID>,
    val variants: Set<UIPlacementVariantID> = emptySet(),
)

enum class UIPlacementFormFactor(form: String) {
    Compact("compact"),
    Regular("regular");

    internal val clientScope = UIPlacementScope("$AndroidHost:$form")
    internal val layers = listOf(UIPlacementScope("global"), UIPlacementScope(form), clientScope)
}

data class UIPlacementProjection(
    val entries: List<UIPlacementEntry>,
    val limit: Int?,
    val variant: UIPlacementVariantID?,
)

/** The chat's own Hub pairing supplies this state. Standalone hosts start with their bundled defaults. */
val LocalUIPlacementState = compositionLocalOf<StateFlow<UIPlacementEditorState>?> { null }

fun UIPlacementSnapshot.project(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
): UIPlacementProjection {
    val accepted = layout.baseline.layers(region, form) + layout.overrides.layers(region, form)
    val available = recommendation.baseline.layers(region, form).flatMap { it.entries.orEmpty() }
        .mapNotNull { entry -> entry.binding?.let { entry.id to it } }.toMap()

    val entries = linkedMapOf<UIPlacementID, UIPlacementEntry>()
    for (bucket in accepted) {
        for (entry in bucket.entries.orEmpty()) {
            val previous = entries[entry.id]
            entries[entry.id] = entry.copy(
                binding = entry.binding ?: previous?.binding,
                visibility = entry.visibility ?: previous?.visibility,
            )
        }
    }
    // Apply order after membership so a broad scope can order items supplied by a narrower one.
    for (id in accepted.flatMap { it.order.orEmpty() }) entries.putIfAbsent(id, UIPlacementEntry(id))
    var ordered = entries.values.toList()
    for (bucket in accepted) {
        val ranked = bucket.order.orEmpty().distinct().mapNotNull(entries::get).associateBy { it.id }
        val inOrder = ranked.values.iterator()
        ordered = ordered.map { if (it.id in ranked) inOrder.next() else it }
    }
    val narrowest = accepted.asReversed()
    return UIPlacementProjection(
        entries = ordered.filter {
            it.id in region.entries && it.visibility in UIPlacementVisibility.ALL &&
                AndroidHost in it.binding?.hosts.orEmpty() && AndroidHost in available[it.id]?.hosts.orEmpty()
        },
        limit = narrowest.firstNotNullOfOrNull { it.limit },
        variant = narrowest.firstNotNullOfOrNull { it.variant?.takeIf(region.variants::contains) },
    )
}

/** Only visibility of a native entry is editable here. Reset addresses its exact client-layer leaf. */
class UIPlacementVisibilityTarget internal constructor(
    private val target: UIPlacementTarget,
    private val adoptBinding: Boolean,
    val hasOverride: Boolean,
) {
    fun change(visibility: UIPlacementVisibility?) = UIPlacementVisibilityEdit(target, visibility, adoptBinding && visibility != null)
}

fun UIPlacementSnapshot.visibilityTarget(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
    id: UIPlacementID,
): UIPlacementVisibilityTarget? {
    if (id !in region.entries || AndroidHost !in recommendation.baseline.layers(region, form).bindingHosts(id)) return null
    val overrides = layout.overrides.layers(region, form)
    val accepted = layout.baseline.layers(region, form) + overrides
    val adoptBinding = AndroidHost !in accepted.bindingHosts(id)
    if (adoptBinding && recommendation.digest.isBlank()) return null
    val ownEntry = overrides.firstOrNull { it.scope == form.clientScope }?.entries?.firstOrNull { it.id == id }
    return UIPlacementVisibilityTarget(
        UIPlacementTarget(form.clientScope, region.id, id),
        adoptBinding,
        hasOverride = ownEntry?.visibility in UIPlacementVisibility.ALL,
    )
}

private fun List<UIPlacementBucket>.layers(region: UIPlacementRegion, form: UIPlacementFormFactor) =
    form.layers.mapNotNull { scope -> firstOrNull { it.scope == scope && it.regionId == region.id } }

private fun List<UIPlacementBucket>.bindingHosts(id: UIPlacementID): List<String> =
    asReversed().firstNotNullOfOrNull { bucket -> bucket.entries?.firstOrNull { it.id == id }?.binding }?.hosts.orEmpty()

private const val AndroidHost = "android"
