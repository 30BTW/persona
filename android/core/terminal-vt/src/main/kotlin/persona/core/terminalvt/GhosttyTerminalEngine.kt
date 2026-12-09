package persona.core.terminalvt

import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TermRow
import persona.core.terminal.TerminalCursor

/** The current viewport, made from whole rows of the latest PTVT snapshots. */
class GhosttyTerminalFrame(
    val cols: Int,
    val rows: Int,
    val screen: List<TermRow>,
    val cursor: TerminalCursor?,
    val cursorStyle: GhosttyTerminalCursorStyle,
    val alternateScreen: Boolean,
)

/** Owns one native VT parser. Callers feed bytes in stream order and close the engine at the end of the stream. */
class GhosttyTerminalEngine private constructor(
    private var handle: Long,
    private var cols: Int,
    private var rows: Int,
) : AutoCloseable {
    private var screen: List<TermRow>? = null

    /** Feed the input slice and acknowledge its damage in a single JNI call. */
    @Synchronized
    fun feed(bytes: ByteArray, offset: Int = 0, length: Int = bytes.size - offset): GhosttyTerminalFrame =
        update(NativeTerminalVt.nativeFeedAndSnapshot(liveHandle(), bytes, offset, length, true))

    /** Read the viewport without replaying bytes. */
    @Synchronized
    fun snapshot(): GhosttyTerminalFrame = update(NativeTerminalVt.nativeSnapshot(liveHandle(), true))

    @Synchronized
    fun resize(cols: Int, rows: Int) {
        val current = liveHandle()
        if (cols == this.cols && rows == this.rows) return
        NativeTerminalVt.nativeResize(current, cols, rows)
        this.cols = cols
        this.rows = rows
        screen = null
    }

    @Synchronized
    fun reset(cols: Int, rows: Int) {
        resize(cols, rows)
        NativeTerminalVt.nativeReset(liveHandle())
        screen = null
    }

    @Synchronized
    override fun close() {
        val current = handle
        handle = 0L
        if (current != 0L) NativeTerminalVt.nativeDestroy(current)
        screen = null
    }

    private fun liveHandle(): Long = handle.also { check(it != 0L) { "The terminal VT engine is closed" } }

    private fun update(bytes: ByteArray): GhosttyTerminalFrame {
        val snapshot = PtvtDecoder.decode(bytes)
        check(snapshot.cols == cols && snapshot.rows == rows) { "Unexpected terminal VT viewport size" }
        val updatedScreen = if (snapshot.damage == PtvtDamage.FULL) {
            snapshot.dirtyRows.map(PtvtRow::cells)
        } else {
            val previous = checkNotNull(screen) { "Missing full terminal VT snapshot" }
            if (snapshot.dirtyRows.isEmpty()) previous else previous.toMutableList().apply {
                snapshot.dirtyRows.forEach { row -> this[row.index] = row.cells }
            }
        }
        screen = updatedScreen
        return GhosttyTerminalFrame(cols, rows, updatedScreen, snapshot.cursor, snapshot.cursorStyle, snapshot.alternateScreen)
    }

    companion object {
        /** Explicit entry point for loading the library. Referencing the engine class has no native side effects. */
        fun create(cols: Int, rows: Int, maxScrollback: Int = ScrollbackGrid.LIMIT): GhosttyTerminalEngine {
            require(cols in 1..0xffff && rows in 1..0xffff) { "Terminal dimensions are out of range" }
            require(maxScrollback >= 0) { "Terminal scrollback is negative" }
            NativeTerminalVt.load()
            return GhosttyTerminalEngine(NativeTerminalVt.nativeCreate(cols, rows, maxScrollback), cols, rows)
        }
    }
}
