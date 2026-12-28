package persona.feature.settings

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementVisibilityTarget
import persona.core.moduleapi.visibilityTarget

class PlacementMoveFilterTest {
    private val region = SecondaryPlacementRegion.HeaderOverflow

    @Test fun fixedRowsAreExcludedFromMovePeersAndNeighborsSkipThem() {
        val first = UIPlacementID("core/conversation.attach-live")
        val fixed = UIPlacementID("core/conversation.todo-detail")
        val last = UIPlacementID("core/conversation.peers")
        val ids = listOf(first, fixed, last)

        val entries = ids.map {
            UIPlacementEntry(it, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.More)
        }
        val bucket = UIPlacementBucket(UIPlacementScope("global"), region.region.id, entries = entries)
        val snapshot = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r"), baseline = listOf(bucket)),
            UIPlacementRecommendation("digest", listOf(bucket)),
        )
        val targets: Map<UIPlacementID, UIPlacementVisibilityTarget> = ids.associateWith { id ->
            requireNotNull(snapshot.visibilityTarget(region.region, UIPlacementFormFactor.Compact, id))
        }

        fun row(id: UIPlacementID, fixedPosition: Boolean) = PlacementRow(
            id = id,
            title = id.raw,
            choice = UIPlacementVisibility.More,
            target = targets[id],
            fixedPosition = fixedPosition,
        )

        val rows = listOf(row(first, false), row(fixed, true), row(last, false))
        val movable = movablePlacementRows(rows).map { it.id }
        assertEquals(listOf(first, last), movable)

        // Moving the first normal row down swaps with the next movable row, skipping the fixed row.
        assertEquals(last, adjacentMoveBeforeId(movable, first, up = false))
        assertNull(adjacentMoveBeforeId(movable, first, up = true))
        assertEquals(first, adjacentMoveBeforeId(movable, last, up = true))
        assertNull(adjacentMoveBeforeId(movable, last, up = false))
    }
}
