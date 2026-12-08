package persona.spacepro.state

/**
 * Pure Kotlin hardware-keyboard shortcut resolver for PICO Space Pro (`android.view.KeyEvent.KEYCODE_*` values
 * mirrored so JVM tests run without Android runtime).
 *
 * Non-hijacking invariants:
 * 1. Plain keys without Cmd/Ctrl never trigger global navigation shortcuts (except `Escape` to dismiss layers).
 * 2. Standard editing chords (`Cmd/Ctrl + C / V / X / A / Z`) are NEVER intercepted.
 * 3. When a live VT terminal is active (`terminalActive == true`), `Ctrl + <key>` is passed through to the
 *    terminal (preserving tmux `Ctrl+B`, bash `Ctrl+K`/`Ctrl+N`/`Ctrl+D`), while `Meta/Cmd + <key>` still works.
 */
enum class SpatialShortcutAction {
    ToggleQuickSwitcher,
    OpenAssistant,
    OpenAgents,
    OpenSettings,
    ToggleSidebar,
    NewAssistantChat,
    ToggleDictation,
    DismissTopLayer,
}

object SpatialKeyboardShortcuts {
    const val KEYCODE_1 = 8
    const val KEYCODE_2 = 9
    const val KEYCODE_B = 30
    const val KEYCODE_D = 32
    const val KEYCODE_K = 39
    const val KEYCODE_N = 42
    const val KEYCODE_COMMA = 55
    const val KEYCODE_ESCAPE = 111

    fun resolve(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        shiftPressed: Boolean,
        terminalActive: Boolean = false,
        canDismissLayer: Boolean = false,
    ): SpatialShortcutAction? {
        if (keyCode == KEYCODE_ESCAPE && !metaPressed && !ctrlPressed && !altPressed) {
            return if (canDismissLayer) SpatialShortcutAction.DismissTopLayer else null
        }
        if (altPressed) return null

        val primaryModifier = if (terminalActive) metaPressed else (metaPressed || ctrlPressed)
        if (!primaryModifier) return null

        if (shiftPressed) {
            return when (keyCode) {
                KEYCODE_D -> SpatialShortcutAction.ToggleDictation
                else -> null
            }
        }

        return when (keyCode) {
            KEYCODE_K -> SpatialShortcutAction.ToggleQuickSwitcher
            KEYCODE_1 -> SpatialShortcutAction.OpenAssistant
            KEYCODE_2 -> SpatialShortcutAction.OpenAgents
            KEYCODE_COMMA -> SpatialShortcutAction.OpenSettings
            KEYCODE_B -> SpatialShortcutAction.ToggleSidebar
            KEYCODE_N -> SpatialShortcutAction.NewAssistantChat
            else -> null
        }
    }
}
