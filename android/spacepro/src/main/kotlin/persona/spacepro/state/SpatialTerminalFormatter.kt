package persona.spacepro.state

import persona.core.domain.ShareRedact
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TermCell
import persona.core.terminal.TermColor
import persona.core.terminal.TermRow
import persona.core.terminal.TermStyle
import persona.core.terminal.TerminalCursor
import persona.core.terminal.TerminalText

/** Compact style run on one rendered terminal line, coalescing adjacent cells with identical attributes. */
data class TerminalStyleSpan(
    val start: Int,
    val end: Int,
    val style: TermStyle,
    val isCursor: Boolean = false,
)

/** One terminal line preserving readable monospace characters plus coalesced ANSI SGR / cursor spans. */
data class TerminalStyledLine(
    val text: String,
    val spans: List<TerminalStyleSpan> = emptyList(),
)

/**
 * Projects [ScrollbackGrid] (`scrollback` + live `screen`) into immutable, ANSI-styled lines
 * with readable Light & Dark Cloud Crystal palette mapping (Wave 4).
 */
internal object SpatialTerminalFormatter {
    const val DEFAULT_MAX_SCROLLBACK_LINES = 500

    fun projectGrid(
        grid: ScrollbackGrid,
        isLive: Boolean,
        maxScrollbackLines: Int = DEFAULT_MAX_SCROLLBACK_LINES,
    ): TerminalSnapshot {
        val scrollbackRows = grid.scrollback
        val keptScrollback = if (scrollbackRows.size > maxScrollbackLines) {
            scrollbackRows.subList(scrollbackRows.size - maxScrollbackLines, scrollbackRows.size)
        } else {
            scrollbackRows
        }
        val cursor = grid.cursor
        val shown = TerminalText.shownRows(grid.screen, cursor?.row)
        val visibleScreen = grid.screen.take(shown)

        val totalRows = keptScrollback.size + visibleScreen.size
        val plainLines = ArrayList<String>(totalRows)
        val styledLines = ArrayList<TerminalStyledLine>(totalRows)

        for (row in keptScrollback) {
            val styled = formatRow(row, cursorCol = null)
            plainLines += styled.text
            styledLines += styled
        }
        visibleScreen.forEachIndexed { rowIdx, row ->
            val cursorCol = cursor?.takeIf { it.row == rowIdx }?.col
            val styled = formatRow(row, cursorCol = cursorCol)
            plainLines += styled.text
            styledLines += styled
        }
        return TerminalSnapshot(
            cols = grid.cols,
            rows = grid.rows,
            lines = plainLines,
            isLive = isLive,
            styledLines = styledLines,
            scrollbackCount = keptScrollback.size,
            cursorRow = cursor?.let { keptScrollback.size + it.row },
            cursorCol = cursor?.col,
        )
    }

    /** Formats a single [TermRow] into readable monospace text + coalesced [TerminalStyleSpan] runs. */
    fun formatRow(row: TermRow, cursorCol: Int? = null): TerminalStyledLine {
        var end = row.size
        while (end > 0 && row[end - 1].isBlank) end--
        if (cursorCol != null && cursorCol >= end) {
            end = cursorCol + 1
        }
        if (end <= 0) return TerminalStyledLine(text = "", spans = emptyList())

        val sb = StringBuilder(end)
        val spans = ArrayList<TerminalStyleSpan>()
        var runStart = -1
        var runStyle: TermStyle? = null
        var runCursor = false

        fun flushRun(currentOffset: Int) {
            val st = runStyle
            if (runStart >= 0 && currentOffset > runStart && (st != null && st != DEFAULT_STYLE || runCursor)) {
                spans += TerminalStyleSpan(
                    start = runStart,
                    end = currentOffset,
                    style = st ?: DEFAULT_STYLE,
                    isCursor = runCursor,
                )
            }
            runStart = -1
            runStyle = null
            runCursor = false
        }

        for (col in 0 until end) {
            val cell = if (col < row.size) row[col] else TermCell.Blank
            // Skip continuation cells emitted after wide CJK glyphs (width == 0)
            if (cell.width == 0) continue
            val isCursor = cursorCol != null && col == cursorCol
            val rawChar = if (cell.style.hidden) " " else cell.text.ifEmpty { " " }
            val shown = TerminalText.readable(rawChar)
            val charStart = sb.length
            sb.append(shown)

            val needsSpan = cell.style != DEFAULT_STYLE || isCursor
            if (!needsSpan) {
                flushRun(charStart)
            } else if (runStart >= 0 && runStyle == cell.style && runCursor == isCursor) {
                // Extend active span seamlessly
            } else {
                flushRun(charStart)
                runStart = charStart
                runStyle = cell.style
                runCursor = isCursor
            }
        }
        flushRun(sb.length)
        return TerminalStyledLine(text = sb.toString(), spans = spans)
    }

    /** Returns credential-redacted plain text ready for the system clipboard. */
    fun copyableText(snapshot: TerminalSnapshot?): String {
        if (snapshot == null || snapshot.lines.isEmpty()) return ""
        val joined = snapshot.lines.joinToString("\n").trimEnd()
        return ShareRedact.stripHubCredentialsInText(joined)
    }

    /**
     * Maps a [TermColor] to an ARGB 32-bit `Long` calibrated for crisp legibility on both
     * Light and Dark Cloud Crystal terminal surfaces. Returns `null` for [TermColor.Standard].
     */
    fun resolveColorArgb(color: TermColor, isDark: Boolean): Long? = when (color) {
        TermColor.Standard -> null
        is TermColor.Indexed -> resolveIndexedColor(color.index, isDark)
        is TermColor.Rgb -> {
            val r = color.red.coerceIn(0, 255)
            val g = color.green.coerceIn(0, 255)
            val b = color.blue.coerceIn(0, 255)
            0xFF000000L or (r.toLong() shl 16) or (g.toLong() shl 8) or b.toLong()
        }
    }

    private fun resolveIndexedColor(index: Int, isDark: Boolean): Long {
        val i = index.coerceIn(0, 255)
        if (i < 16) return if (isDark) ANSI_16_DARK[i] else ANSI_16_LIGHT[i]
        if (i < 232) {
            val c = i - 16
            val r = CUBE_LEVELS[c / 36]
            val g = CUBE_LEVELS[(c / 6) % 6]
            val b = CUBE_LEVELS[c % 6]
            return 0xFF000000L or (r.toLong() shl 16) or (g.toLong() shl 8) or b.toLong()
        }
        val gray = 8 + (i - 232) * 10
        return 0xFF000000L or (gray.toLong() shl 16) or (gray.toLong() shl 8) or gray.toLong()
    }

    private val DEFAULT_STYLE = TermStyle()

    private val CUBE_LEVELS = intArrayOf(0, 95, 135, 175, 215, 255)

    // Calibrated ANSI-16 palettes matching Persona's Light & Dark Cloud Crystal readability.
    private val ANSI_16_DARK = longArrayOf(
        0xFF1F2329, // 0 Black
        0xFFFF6B6B, // 1 Red
        0xFF4CC38A, // 2 Green
        0xFFFFB224, // 3 Yellow
        0xFF4DA3FF, // 4 Blue
        0xFFD28CFF, // 5 Magenta
        0xFF56D4DD, // 6 Cyan
        0xFFE6E9EE, // 7 White
        0xFF7D8590, // 8 Bright Black (Gray)
        0xFFFF8A80, // 9 Bright Red
        0xFF6FE3A8, // 10 Bright Green
        0xFFFFD166, // 11 Bright Yellow
        0xFF79B8FF, // 12 Bright Blue
        0xFFE2AEFF, // 13 Bright Magenta
        0xFF7CE8F0, // 14 Bright Cyan
        0xFFFFFFFF, // 15 Bright White
    )

    private val ANSI_16_LIGHT = longArrayOf(
        0xFF1A1D21, // 0 Black
        0xFFC62828, // 1 Red
        0xFF1B7A43, // 2 Green
        0xFF9A5B00, // 3 Yellow
        0xFF005CC5, // 4 Blue
        0xFF7B2CBF, // 5 Magenta
        0xFF006F7A, // 6 Cyan
        0xFF4A5058, // 7 White (muted slate on light card)
        0xFF6A737D, // 8 Bright Black
        0xFFD32F2F, // 9 Bright Red
        0xFF22863A, // 10 Bright Green
        0xFFB06500, // 11 Bright Yellow
        0xFF0366D6, // 12 Bright Blue
        0xFF8B35C9, // 13 Bright Magenta
        0xFF00838F, // 14 Bright Cyan
        0xFF24292E, // 15 Bright White (ink contrast on light surface)
    )
}
