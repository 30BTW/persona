package persona.core.terminal

/** The viewport operations used by [ScrollbackGrid] to replay terminal frames. */
interface TerminalGridEngine {
    val cols: Int
    val rows: Int
    /** A snapshot that stays valid after another feed or reset. */
    val lines: List<TermRow>
    val cursor: TerminalCursor?

    fun reset(cols: Int, rows: Int)
    fun feed(bytes: ByteArray)
}
