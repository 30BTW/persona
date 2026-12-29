package persona.spacepro.voice.kws

import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Runs the real capture thread against a recorder that behaves like AudioRecord: silent until started. */
class WakeWordAudioLoopTest {
    private val opened = CopyOnWriteArrayList<Recorder>()
    private val errors = CopyOnWriteArrayList<String>()
    private val listening = CopyOnWriteArrayList<Boolean>()
    private val hits = AtomicInteger()
    private val silences = AtomicInteger()
    private val live = AtomicInteger()
    private val mostLive = AtomicInteger()

    @Volatile
    private var startable = true

    /** While set, the capture thread is held inside a read, as it is for up to 100 ms on the headset. */
    @Volatile
    private var readGate: CountDownLatch? = null
    private val reading = CountDownLatch(1)

    private inner class Recorder : WakeRecorder {
        override val audioSessionId = 40 + opened.size

        @Volatile
        override var isRecording = false
        var silence: () -> Unit = {}

        override fun start(onSilenced: () -> Unit): Boolean {
            silence = onSilenced
            if (!startable) return false
            isRecording = true
            val now = live.incrementAndGet()
            val _ = mostLive.accumulateAndGet(now, ::maxOf)
            return true
        }

        override fun read(buffer: ShortArray): Int {
            readGate?.let { gate ->
                reading.countDown()
                assertTrue(gate.await(5, TimeUnit.SECONDS))
            }
            if (!isRecording) return 0
            Thread.sleep(1)
            return buffer.size
        }

        @Synchronized
        override fun stop() {
            if (isRecording) {
                isRecording = false
                val _ = live.decrementAndGet()
            }
        }

        override fun release() = stop()
    }

    private val spotter = object : WakeWordSpotter {
        @Volatile
        var speak = false
        override fun feedPcm16(samples: ShortArray, count: Int): WakeWordHit? =
            if (speak) WakeWordHit("test").also { speak = false } else null
        override fun reset() = Unit
        override fun close() = Unit
    }

    private val loop = WakeWordAudioLoop(
        spotter = spotter,
        canListen = { true },
        onWakeDetected = { val _ = hits.incrementAndGet() },
        onSilenced = { val _ = silences.incrementAndGet() },
        onError = { errors += it },
        onListeningChanged = { listening += it },
        openRecorder = { Recorder().also { opened += it } },
    )

    @After
    fun close() = loop.close()

    private fun eventually(what: String, condition: () -> Boolean) {
        val deadline = System.nanoTime() + 5_000_000_000L
        while (!condition()) {
            assertTrue("timed out waiting for: $what", System.nanoTime() < deadline)
            Thread.sleep(2)
        }
    }

    @Test
    fun startingReallyRecordsAndHearsTheWakeWord() {
        assertTrue(loop.start())
        eventually("listening") { listening.lastOrNull() == true }
        assertEquals(40, loop.audioSessionId)
        spotter.speak = true
        eventually("hit") { hits.get() == 1 }
        assertEquals(1, opened.size)
    }

    @Test
    fun aRefusedMicrophoneIsReportedOnceInsteadOfReopenedForever() {
        startable = false
        assertTrue(loop.start())
        eventually("error") { errors.isNotEmpty() }
        Thread.sleep(50)
        assertEquals(1, opened.size)
        assertEquals(1, errors.size)
        assertTrue(listening.isEmpty())
    }

    @Test
    fun pausingLetsGoOfTheMicrophoneAndResumingListensAgain() {
        assertTrue(loop.start())
        eventually("listening") { listening.lastOrNull() == true }
        loop.pauseForActiveCapture()
        eventually("released") { loop.audioSessionId == null }
        assertEquals(0, live.get())
        loop.resumeAfterActiveCapture()
        eventually("listening again") { listening.toList() == listOf(true, false, true) }
        assertEquals(1, live.get())
    }

    @Test
    fun aPauseThatEndsDuringOneReadOpensAFreshRecorder() {
        assertTrue(loop.start())
        eventually("listening") { listening.lastOrNull() == true }
        val gate = CountDownLatch(1)
        readGate = gate
        assertTrue(reading.await(5, TimeUnit.SECONDS))
        loop.pauseForActiveCapture()
        loop.resumeAfterActiveCapture()
        readGate = null
        gate.countDown()
        spotter.speak = true
        eventually("hears through a new recorder") { hits.get() == 1 }
        assertEquals(2, opened.size)
        assertEquals(1, mostLive.get())
    }

    @Test
    fun rapidPausesNeverLeaveTheLoopDeafOrOpenTwoRecorders() {
        assertTrue(loop.start())
        repeat(300) {
            loop.pauseForActiveCapture()
            loop.resumeAfterActiveCapture()
            loop.stop()
            assertTrue(loop.start())
        }
        spotter.speak = true
        eventually("still hears") { hits.get() == 1 }
        assertEquals(1, mostLive.get())
        assertTrue("$errors", errors.isEmpty())
    }

    @Test
    fun systemSilenceStopsUntilSomeoneRetries() {
        assertTrue(loop.start())
        eventually("listening") { listening.lastOrNull() == true }
        opened.last().silence()
        eventually("released") { loop.audioSessionId == null }
        assertEquals(1, silences.get())
        assertFalse(loop.start())
        assertEquals(1, opened.size)
        assertTrue(loop.retryAfterSilence())
        eventually("listening again") { listening.lastOrNull() == true && opened.size == 2 }
    }
}
