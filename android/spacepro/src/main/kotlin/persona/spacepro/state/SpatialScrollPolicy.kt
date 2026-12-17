package persona.spacepro.state

import persona.core.contracts.SessionKey

/**
 * Identifies the bottom-most visible content state of a chat or terminal list so follow-bottom
 * auto-scroll tracks both new items AND in-place streaming token growth without yanking users reading history.
 */
internal data class ScrollTailFingerprint(
    val sessionKey: SessionKey,
    val itemCount: Int,
    val tailLength: Int,
    val tailId: String,
)

/** Pure JVM-testable follow-bottom scroll policy shared by [ConversationPane] and [LiveTerminalPanel] (Wave 4). */
internal object SpatialFollowBottomPolicy {
    /**
     * Returns true when the list is empty or the last visible item is within [thresholdItems] of the tail,
     * meaning the user has not scrolled up into history.
     */
    fun isNearBottom(
        totalCount: Int,
        lastVisibleIndex: Int?,
        thresholdItems: Int = 1,
    ): Boolean {
        if (totalCount <= 1) return true
        val lastVisible = lastVisibleIndex ?: return true
        return lastVisible >= (totalCount - 1 - thresholdItems.coerceAtLeast(0))
    }

    /**
     * Decides whether a new tail state should scroll to bottom:
     * - Always scrolls on initial load or when switching to a different session.
     * - While in the same session, scrolls ONLY when [wasPinnedToBottom] is true AND content actually changed
     *   (new items added or active streaming tail grew).
     */
    fun shouldAutoScroll(
        wasPinnedToBottom: Boolean,
        previous: ScrollTailFingerprint?,
        current: ScrollTailFingerprint?,
    ): Boolean {
        if (current == null || current.itemCount <= 0) return false
        if (previous == null || previous.sessionKey != current.sessionKey) return true
        if (!wasPinnedToBottom) return false
        return current.itemCount > previous.itemCount ||
            current.tailId != previous.tailId ||
            current.tailLength != previous.tailLength
    }
}

/** Pure clamped zoom & drag-pan math for [SpatialImageLightbox] (Wave 4). */
internal object SpatialLightboxPan {
    const val MIN_ZOOM = 1f
    const val MAX_ZOOM = 2.5f
    const val ZOOM_STEP = 0.5f

    fun clampZoom(value: Float): Float =
        if (value.isFinite()) value.coerceIn(MIN_ZOOM, MAX_ZOOM) else MIN_ZOOM

    fun zoomIn(current: Float): Float = clampZoom(current + ZOOM_STEP)

    fun zoomOut(current: Float): Float = clampZoom(current - ZOOM_STEP)

    /**
     * Clamps translation `(offsetX, offsetY)` strictly within the zoomed image's overflow bounds
     * so dragging a zoomed screenshot never pans it off-screen and zooming back to `1x` always recenters `(0, 0)`.
     */
    fun clampOffset(
        offsetX: Float,
        offsetY: Float,
        zoom: Float,
        viewportWidthPx: Float,
        viewportHeightPx: Float,
    ): Pair<Float, Float> {
        val safeZoom = clampZoom(zoom)
        if (safeZoom <= MIN_ZOOM || !viewportWidthPx.isFinite() || !viewportHeightPx.isFinite() ||
            viewportWidthPx <= 0f || viewportHeightPx <= 0f
        ) {
            return 0f to 0f
        }
        val maxX = ((safeZoom - 1f) * viewportWidthPx) / 2f
        val maxY = ((safeZoom - 1f) * viewportHeightPx) / 2f
        val safeX = if (offsetX.isFinite()) offsetX.coerceIn(-maxX, maxX) else 0f
        val safeY = if (offsetY.isFinite()) offsetY.coerceIn(-maxY, maxY) else 0f
        return safeX to safeY
    }
}
