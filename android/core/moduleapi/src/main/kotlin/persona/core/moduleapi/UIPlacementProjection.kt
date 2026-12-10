package persona.core.moduleapi

import androidx.compose.runtime.compositionLocalOf
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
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

    internal val layers = listOf("global", form, "android:$form").map(::UIPlacementScope)
}

data class UIPlacementProjection(
    val entries: List<UIPlacementEntry>,
    val limit: Int?,
    val variant: UIPlacementVariantID?,
)

/** The chat's own Hub pairing supplies this state. Standalone hosts start with their bundled defaults. */
val LocalUIPlacementSnapshots = compositionLocalOf<StateFlow<UIPlacementSnapshot?>?> { null }

fun UIPlacementSnapshot.project(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
): UIPlacementProjection {
    fun List<UIPlacementBucket>.layers() = form.layers.mapNotNull { scope ->
        firstOrNull { it.scope == scope && it.regionId == region.id }
    }
    val accepted = layout.baseline.layers() + layout.overrides.layers()
    val available = recommendation.baseline.layers().flatMap { it.entries.orEmpty() }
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

private const val AndroidHost = "android"
