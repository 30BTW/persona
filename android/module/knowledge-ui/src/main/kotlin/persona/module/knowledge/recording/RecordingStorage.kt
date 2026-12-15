package persona.module.knowledge.recording

import persona.core.contracts.JsonCodec
import java.io.File
import java.time.Instant
import java.time.OffsetDateTime
import java.time.temporal.ChronoUnit

/**
 * Persistent local storage for meeting recordings (`filesDir/recordings/<uuid>/`, never `cacheDir`).
 *
 * Uses atomic temp-file rewrites for `recording.json` and `sync.json`. On startup, [recoverInterrupted]
 * retains all finalized segments of any recording left `active = true` by a crash or OS kill, deletes
 * unfinished tail files, marks the recording complete for upload, and never restarts the microphone.
 */
internal class RecordingStorage(
    private val rootDir: File,
    private val nowMillis: () -> Long = System::currentTimeMillis,
) {
    private val lock = Any()
    private val syncFile: File get() = File(rootDir, SYNC_FILE)

    init {
        rootDir.mkdirs()
    }

    fun recordingDir(id: String): File {
        require(isSafeRecordingId(id)) { "Unsafe recording id: $id" }
        return File(rootDir, id).also { it.mkdirs() }
    }

    fun segmentFile(id: String, fileName: String): File {
        require(fileName.isNotBlank() && !fileName.contains('/') && !fileName.contains('\\') && fileName != "." && fileName != "..")
        return File(recordingDir(id), fileName)
    }

    fun listRecordings(): List<LocalRecordingRecord> = synchronized(lock) {
        val dirs = rootDir.listFiles()?.filter { it.isDirectory && isSafeRecordingId(it.name) }.orEmpty()
        dirs.mapNotNull { dir -> readRecord(File(dir, RECORD_FILE)) }
            .sortedByDescending { it.startedAtIso }
    }

    fun read(id: String): LocalRecordingRecord? = synchronized(lock) {
        if (!isSafeRecordingId(id)) return@synchronized null
        readRecord(File(File(rootDir, id), RECORD_FILE))
    }

    fun save(record: LocalRecordingRecord): LocalRecordingRecord = synchronized(lock) {
        val dir = recordingDir(record.id)
        writeAtomically(File(dir, RECORD_FILE), JsonCodec.encodeToString(LocalRecordingRecord.serializer(), record))
        record
    }

    fun update(id: String, transform: (LocalRecordingRecord) -> LocalRecordingRecord): LocalRecordingRecord? = synchronized(lock) {
        val existing = read(id) ?: return@synchronized null
        val updated = transform(existing)
        save(updated)
    }

    fun deleteRecording(id: String): Boolean = synchronized(lock) {
        if (!isSafeRecordingId(id)) return@synchronized false
        val dir = File(rootDir, id)
        if (!dir.exists()) return@synchronized false
        dir.deleteRecursively()
    }

    fun deletePcmAfterUpload(id: String, pcmFileName: String?) = synchronized(lock) {
        if (pcmFileName.isNullOrBlank() || !isSafeRecordingId(id)) return@synchronized
        val file = File(File(rootDir, id), pcmFileName)
        if (file.exists()) file.delete()
    }

    fun readSyncState(): RecordingSyncStoreState = synchronized(lock) {
        if (!syncFile.exists()) return@synchronized RecordingSyncStoreState()
        runCatching { JsonCodec.decodeFromString(RecordingSyncStoreState.serializer(), syncFile.readText()) }
            .getOrElse { RecordingSyncStoreState() }
    }

    fun saveSyncState(state: RecordingSyncStoreState) = synchronized(lock) {
        rootDir.mkdirs()
        writeAtomically(syncFile, JsonCodec.encodeToString(RecordingSyncStoreState.serializer(), state))
    }

    /**
     * Abnormal-exit recovery (`docs/apple/recording.md` "Abnormal exit"):
     * - Any recording still marked `active = true` from a previous process is finalized from its
     *   completed segments only.
     * - Any unfinished tail files (`*.tmp` or non-finalized segments) are deleted.
     * - Never restarts the microphone.
     * Returns the list of recovered recordings.
     */
    fun recoverInterrupted(): List<LocalRecordingRecord> = synchronized(lock) {
        val recovered = mutableListOf<LocalRecordingRecord>()
        val dirs = rootDir.listFiles()?.filter { it.isDirectory && isSafeRecordingId(it.name) }.orEmpty()
        for (dir in dirs) {
            // Delete orphaned temporary segment tails
            dir.listFiles()?.forEach { child ->
                if (child.name.endsWith(".tmp") || child.name.endsWith(".part")) {
                    child.delete()
                }
            }
            val record = readRecord(File(dir, RECORD_FILE)) ?: continue
            if (!record.active) continue

            val keptSegments = mutableListOf<LocalRecordingSegment>()
            for (seg in record.segments) {
                val aac = File(dir, seg.aacFileName)
                val pcm = seg.pcmFileName?.let { File(dir, it) }
                val hasValidAudio = seg.finalized && ((aac.exists() && aac.length() > 0L) || (pcm != null && pcm.exists() && pcm.length() > 0L))
                if (hasValidAudio) {
                    keptSegments += seg
                } else {
                    if (aac.exists()) aac.delete()
                    if (pcm != null && pcm.exists()) pcm.delete()
                }
            }

            val totalDuration = keptSegments.sumOf { it.durationSeconds }
            val endedAtIso = computeEndedAtIso(record.startedAtIso, totalDuration, nowMillis())
            val nextRevision = maxOf(record.revision + 1L, nowMillis())
            val finalized = record.copy(
                active = false,
                complete = true,
                recovered = true,
                durationSeconds = totalDuration,
                endedAtIso = endedAtIso,
                revision = nextRevision,
                segments = keptSegments,
            )
            save(finalized)
            recovered += finalized
        }
        recovered
    }

    /**
     * Deletes inactive local recordings older than [audioDays] (`0` means keep forever).
     * Active recordings are never touched.
     */
    fun pruneExpired(audioDays: Int, nowInstant: Instant = Instant.ofEpochMilli(nowMillis())): List<String> = synchronized(lock) {
        if (audioDays <= 0) return@synchronized emptyList()
        val cutoff = nowInstant.minus(audioDays.toLong(), ChronoUnit.DAYS)
        val removed = mutableListOf<String>()
        for (record in listRecordings()) {
            if (record.active) continue
            val started = runCatching { OffsetDateTime.parse(record.startedAtIso).toInstant() }.getOrNull() ?: continue
            if (started.isBefore(cutoff)) {
                if (deleteRecording(record.id)) removed += record.id
            }
        }
        removed
    }

    private fun readRecord(file: File): LocalRecordingRecord? {
        if (!file.exists()) return null
        return runCatching { JsonCodec.decodeFromString(LocalRecordingRecord.serializer(), file.readText()) }.getOrNull()
    }

    private fun writeAtomically(target: File, content: String) {
        val parent = target.parentFile
        if (parent != null && !parent.exists()) parent.mkdirs()
        val tmp = File(parent, "${target.name}.tmp")
        tmp.writeText(content)
        if (!tmp.renameTo(target)) {
            target.writeText(content)
            tmp.delete()
        }
    }

    companion object {
        private const val RECORD_FILE = "recording.json"
        private const val SYNC_FILE = "sync.json"
        private val SAFE_ID = Regex("^[a-zA-Z0-9_-]{1,80}$")

        fun isSafeRecordingId(id: String): Boolean = SAFE_ID.matches(id)

        fun computeEndedAtIso(startedAtIso: String, durationSeconds: Double, fallbackEpochMs: Long): String {
            val started = runCatching { OffsetDateTime.parse(startedAtIso) }.getOrNull()
            return if (started != null) {
                started.plusNanos((durationSeconds * 1_000_000_000.0).toLong().coerceAtLeast(0L)).toString()
            } else {
                Instant.ofEpochMilli(fallbackEpochMs).toString()
            }
        }
    }
}
