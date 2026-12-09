package persona.core.terminalvt.android

import org.junit.Assert.assertThrows
import org.junit.Test

class AndroidTerminalVtTest {
    @Test fun invalidDimensionsAreRejectedBeforeLoadingThePackagedLibrary() {
        // The Android ELF is unavailable on this JVM. An eager load would throw UnsatisfiedLinkError.
        assertThrows(IllegalArgumentException::class.java) { AndroidTerminalVt.create(cols = 0, rows = 24) }
    }
}
