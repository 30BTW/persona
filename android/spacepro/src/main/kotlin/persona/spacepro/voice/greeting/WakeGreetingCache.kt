package persona.spacepro.voice.greeting

import android.content.Context
import java.io.File
import java.io.IOException
import java.nio.file.AtomicMoveNotSupportedException
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.util.Locale

internal const val MAX_WAKE_GREETING_CACHE_FILES = 5

/** A small, content-addressed cache shared by the Hub synthesizer and the instant player. */
class WakeGreetingCache internal constructor(
    private val directory: File,
    private val clock: () -> Long = { System.currentTimeMillis() },
) {
    constructor(context: Context) : this(File(context.applicationContext.cacheDir, CACHE_DIRECTORY_NAME))

    private val lock = Any()

    internal fun fileFor(hubBaseUrl: String, route: String, text: String): File =
        File(directory, cacheKey(hubBaseUrl, route, text) + CACHE_FILE_SUFFIX)

    internal fun find(hubBaseUrl: String, route: String, text: String): File? = synchronized(lock) {
        val file = fileFor(hubBaseUrl, route, text)
        if (!file.isFile) return@synchronized null
        if (file.length() <= 0L) {
            file.delete()
            return@synchronized null
        }
        file.setLastModified(clock())
        file
    }

    /** Writes beside the destination and renames only after every byte has arrived. */
    internal fun store(hubBaseUrl: String, route: String, text: String, bytes: ByteArray): File? =
        synchronized(lock) {
            if (bytes.isEmpty()) return@synchronized null
            if (!directory.isDirectory && !directory.mkdirs()) return@synchronized null
            val destination = fileFor(hubBaseUrl, route, text)
            val temporary = try {
                File.createTempFile(destination.nameWithoutExtension + "-", ".tmp", directory)
            } catch (_: IOException) {
                return@synchronized null
            } catch (_: SecurityException) {
                return@synchronized null
            }
            try {
                temporary.outputStream().use { output -> output.write(bytes) }
                moveIntoPlace(temporary, destination)
                destination.setLastModified(clock())
                pruneLocked()
                destination
            } catch (_: IOException) {
                temporary.delete()
                null
            } catch (_: SecurityException) {
                temporary.delete()
                null
            }
        }

    internal fun invalidate(file: File) {
        synchronized(lock) {
            if (file.absoluteFile.parentFile == directory.absoluteFile) {
                file.delete()
            }
        }
    }

    private fun moveIntoPlace(temporary: File, destination: File) {
        try {
            Files.move(
                temporary.toPath(),
                destination.toPath(),
                StandardCopyOption.REPLACE_EXISTING,
                StandardCopyOption.ATOMIC_MOVE,
            )
        } catch (_: AtomicMoveNotSupportedException) {
            Files.move(temporary.toPath(), destination.toPath(), StandardCopyOption.REPLACE_EXISTING)
        }
    }

    private fun pruneLocked() {
        val cacheFiles = directory.listFiles()?.filter {
            it.isFile && it.name.endsWith(CACHE_FILE_SUFFIX)
        }.orEmpty()
        cacheFiles.sortedWith(
            compareByDescending<File> { it.lastModified() }.thenBy { it.name },
        ).drop(MAX_WAKE_GREETING_CACHE_FILES).forEach { it.delete() }
    }

    private fun cacheKey(hubBaseUrl: String, route: String, text: String): String {
        val input = "$hubBaseUrl|$route|$text".toByteArray(Charsets.UTF_8)
        return MessageDigest.getInstance("SHA-256").digest(input).joinToString(separator = "") { byte ->
            "%02x".format(Locale.ROOT, byte.toInt() and 0xff)
        }
    }

    private companion object {
        const val CACHE_DIRECTORY_NAME = "wake-greeting"
        const val CACHE_FILE_SUFFIX = ".audio"
    }
}
