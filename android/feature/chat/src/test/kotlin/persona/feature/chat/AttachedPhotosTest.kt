package persona.feature.chat

import android.graphics.Bitmap
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.ByteArrayOutputStream
import java.util.Base64
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitLog
import persona.core.contracts.api.SessionGitShow
import persona.core.contracts.api.SessionGitStatus

/** The process keeps message photos by the memory they take, whatever their number. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35])
class AttachedPhotosTest {
    private class Files(private val picture: ByteArray) : SessionFiles {
        private val data = Base64.getEncoder().encodeToString(picture)
        val reads = mutableListOf<String>()

        override suspend fun file(machineId: String, cwd: String, path: String): SessionFileContent {
            reads += path
            return SessionFileContent(path, path.substringAfterLast('/'), picture.size.toLong(), "image/png", data = data)
        }
        override suspend fun directory(machineId: String, cwd: String, path: String) = SessionDirectory(path)
        override suspend fun status(machineId: String, cwd: String) = SessionGitStatus(false)
        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean) = SessionGitDiff()
        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int) = SessionGitLog()
        override suspend fun show(machineId: String, cwd: String, hash: String) = SessionGitShow(SessionGitCommit(hash))
    }

    @Before fun forget() = AttachedPhotos.clearCaches()
    @After fun forgetAgain() = AttachedPhotos.clearCaches()

    @Test fun largePhotosAreKeptUpToAByteBudget() = runTest {
        val files = Files(ByteArray(2 * 1024 * 1024))
        val photos = AttachedPhotos(files, "studio", "/work")
        for (n in 1..12) photos.bytes("/photos/$n.png")
        files.reads.clear()
        // Newest first, until one has to be read again: 8 MiB hold four of the largest files a computer returns.
        val held = (12 downTo 1).takeWhile { photos.bytes("/photos/$it.png"); files.reads.isEmpty() }
        assertEquals(listOf(12, 11, 10, 9), held)
    }

    @Test fun manySmallPhotosAllStay() = runTest {
        val files = Files(ByteArray(64 * 1024))
        val photos = AttachedPhotos(files, "studio", "/work")
        for (n in 1..100) photos.bytes("/photos/$n.png")
        files.reads.clear()
        for (n in 1..100) photos.bytes("/photos/$n.png")
        assertEquals(emptyList<String>(), files.reads)
    }

    @Test fun thumbnailsAreKeptUpToAByteBudget() = runTest {
        // Drawn at 700 × 700: 1.87 MiB each, so 16 MiB hold eight.
        val png = ByteArrayOutputStream().also {
            Bitmap.createBitmap(700, 700, Bitmap.Config.ARGB_8888).compress(Bitmap.CompressFormat.PNG, 100, it)
        }.toByteArray()
        val photos = AttachedPhotos(Files(png), "studio", "/work")
        val first = (1..12).associateWith { photos.thumbnail("/photos/$it.png", 360) }
        val held = (12 downTo 1).takeWhile { photos.thumbnail("/photos/$it.png", 360) === first[it] }
        assertEquals(listOf(12, 11, 10, 9, 8, 7, 6, 5), held)
        assertSame(photos.thumbnail("/photos/12.png", 360), photos.thumbnail("/photos/12.png", 360))
    }
}
