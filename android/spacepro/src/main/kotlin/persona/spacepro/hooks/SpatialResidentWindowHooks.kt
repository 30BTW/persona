package persona.spacepro.hooks

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.util.Log
import com.pico.spatial.ui.foundation.dsl.Placement
import com.pico.spatial.ui.foundation.dsl.PlacementContext
import com.pico.spatial.ui.platform.containers.closeWindowContainer
import com.pico.spatial.ui.platform.containers.openWindowContainer
import persona.spacepro.COMMAND_BAR_WINDOW_ID
import persona.spacepro.MICRO_ANCHOR_WINDOW_ID
import persona.spacepro.POPUP_CARD_WINDOW_ID
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.PopupPlacement

/**
 * Opens the resident windows through the spatial SDK. Cards arrive on socket threads, so the SDK call always moves to the
 * main thread; what it reports there is only logged, because the card router judges success by the first drawn frame.
 */
internal object SpatialResidentWindowHooks : SpatialResidentWindows {
    private const val TAG = "PersonaSpaceProHooks"
    private const val WINDOW_TAG = "resident"
    private val main by lazy { Handler(Looper.getMainLooper()) }

    @Volatile
    private var cardPlacement: PopupPlacement = PopupPlacement.BelowGaze

    override fun openAnchor(context: Context): Boolean = open(context, MICRO_ANCHOR_WINDOW_ID)
    override fun closeAnchor(context: Context) = close(context, MICRO_ANCHOR_WINDOW_ID)

    override fun openCard(context: Context, item: PopupItem): Boolean {
        cardPlacement = item.placement
        return open(context, POPUP_CARD_WINDOW_ID)
    }

    override fun closeCard(context: Context) = close(context, POPUP_CARD_WINDOW_ID)
    override fun openCommandBar(context: Context): Boolean = open(context, COMMAND_BAR_WINDOW_ID)
    override fun closeCommandBar(context: Context) = close(context, COMMAND_BAR_WINDOW_ID)

    /** The anchor sits at the right edge of whichever Persona window is open; alone, the system places it. */
    fun anchorPlacement(context: PlacementContext): Placement {
        val neighbour = context.containers.firstOrNull { it.id !in RESIDENT_IDS } ?: return Placement.none()
        return Placement.right(neighbour)
    }

    /** Ordinary cards unfold beside the anchor. Urgent ones take the system's default place in front of the user. */
    fun cardPlacement(context: PlacementContext): Placement {
        if (cardPlacement != PopupPlacement.AnchorSide) return Placement.none()
        val anchor = context.containers.firstOrNull { it.id == MICRO_ANCHOR_WINDOW_ID } ?: return Placement.none()
        return Placement.left(anchor)
    }

    private fun open(context: Context, id: String): Boolean = main.post {
        val failure = runCatching { context.openWindowContainer(id = id, tag = WINDOW_TAG) }.exceptionOrNull()
        if (failure != null) Log.w(TAG, "window_open_failed window=$id error=${failure.javaClass.simpleName}")
    }

    private fun close(context: Context, id: String) {
        val _ = main.post {
            // Closing a window that is not open is normal here: a card can be answered before it was drawn.
            val _ = runCatching { context.closeWindowContainer(id = id, tag = WINDOW_TAG) }
        }
    }

    private val RESIDENT_IDS = setOf(MICRO_ANCHOR_WINDOW_ID, POPUP_CARD_WINDOW_ID, COMMAND_BAR_WINDOW_ID)
}
