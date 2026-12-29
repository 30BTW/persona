package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.voice.BargeInController
import persona.spacepro.voice.BargeInEvent
import persona.spacepro.voice.BargeInMode
import persona.spacepro.voice.BargeInTrigger
import persona.spacepro.voice.MicAudioSource
import persona.spacepro.voice.MicBlockReason
import persona.spacepro.voice.MicNotice
import persona.spacepro.voice.MicPlanScheduler
import persona.spacepro.voice.MicSituation
import persona.spacepro.voice.OfficeActionLevel
import persona.spacepro.voice.OfficeBlockReason
import persona.spacepro.voice.OfficeCommand
import persona.spacepro.voice.OfficeState
import persona.spacepro.voice.VoiceCueCache
import persona.spacepro.voice.VoiceCueMissReason
import persona.spacepro.voice.VoiceCueSink
import persona.spacepro.voice.VoiceCueSpec
import persona.spacepro.voice.VoiceCueState
import persona.spacepro.voice.VoiceCues
import persona.spacepro.voice.WhisperOfficeModeController

class SpaceProVoicePipelineTest {
    @Test
    fun micPlanUsesRecognitionWithoutPrivacyFlagForStreamingAndConcurrentCapture() {
        val scheduler = MicPlanScheduler()

        val streaming = scheduler.plan(MicSituation(streaming = true))
        assertTrue(streaming.captureAllowed)
        assertEquals(MicAudioSource.VOICE_RECOGNITION, streaming.source)
        assertFalse(streaming.privacySensitive)
        assertFalse(streaming.hardwareAec)
        assertFalse(streaming.bargeInSupported)
        assertEquals(MicNotice.MAC_MEETING_STATUS_UNKNOWN, streaming.notice)

        val otherCapture = scheduler.plan(MicSituation(otherVoipCapture = true))
        assertEquals(MicAudioSource.VOICE_RECOGNITION, otherCapture.source)
        assertFalse(otherCapture.privacySensitive)

        val macMeetingKnown = scheduler.plan(
            MicSituation(streaming = true, macMeetingActive = false),
        )
        assertNull(macMeetingKnown.notice)
    }

    @Test
    fun micPlanUsesCommunicationAndHardwareAecOnlyOutsideConcurrentCapture() {
        val plan = MicPlanScheduler().plan(MicSituation(streaming = false))

        assertTrue(plan.captureAllowed)
        assertEquals(MicAudioSource.VOICE_COMMUNICATION, plan.source)
        assertTrue(plan.privacySensitive)
        assertTrue(plan.hardwareAec)
        assertTrue(plan.bargeInSupported)
    }

    @Test
    fun micPlanFailsClosedForMuteOffHeadMeetingsAndInvisibleWindow() {
        val scheduler = MicPlanScheduler()

        assertEquals(
            MicBlockReason.USER_MUTED,
            scheduler.plan(MicSituation(userMuted = true)).blockReason,
        )
        assertEquals(
            MicBlockReason.OFF_HEAD,
            scheduler.plan(MicSituation(offHead = true)).blockReason,
        )
        assertEquals(
            MicBlockReason.MEETING_ACTIVE,
            scheduler.plan(MicSituation(meetingActive = true)).blockReason,
        )
        assertEquals(
            MicBlockReason.MAC_MEETING_ACTIVE,
            scheduler.plan(MicSituation(streaming = true, macMeetingActive = true)).blockReason,
        )
        assertEquals(
            MicBlockReason.WINDOW_NOT_VISIBLE,
            scheduler.plan(MicSituation(windowVisible = false)).blockReason,
        )
    }

    @Test
    fun backgroundHotwordRequiresVisibilityFlagAndNoConcurrentVoipCapture() {
        val scheduler = MicPlanScheduler()

        val hidden = scheduler.plan(
            MicSituation(windowVisible = false, hotwordEnabled = true),
        )
        assertEquals(MicAudioSource.VOICE_RECOGNITION, hidden.source)
        assertTrue(hidden.privacySensitive)

        val concurrent = scheduler.plan(
            MicSituation(
                windowVisible = false,
                hotwordEnabled = true,
                otherVoipCapture = true,
            ),
        )
        assertFalse(concurrent.captureAllowed)
        assertEquals(MicBlockReason.WINDOW_NOT_VISIBLE, concurrent.blockReason)

        val disabled = scheduler.plan(MicSituation(windowVisible = false))
        assertFalse(disabled.captureAllowed)
    }

    @Test
    fun clientSilenceFuseStopsOnceAndRequiresExplicitUserRetry() {
        val scheduler = MicPlanScheduler()
        scheduler.beginCaptureAttempt()

        val silentButAudible = scheduler.onPcmFrame(clientSilenced = false, audible = true)
        assertFalse(silentButAudible.stopCapture)
        assertTrue(silentButAudible.showListening)

        val silenced = scheduler.onPcmFrame(clientSilenced = true, audible = true)
        assertTrue(silenced.stopCapture)
        assertFalse(silenced.showListening)
        assertEquals(MicBlockReason.CLIENT_SILENCED, silenced.reason)
        assertTrue(scheduler.isSilenceFuseTripped)
        assertEquals(
            MicBlockReason.CLIENT_SILENCED,
            scheduler.plan(MicSituation(streaming = true)).blockReason,
        )

        // A later audible/RMS-heavy frame cannot clear the platform silence fuse.
        val later = scheduler.onPcmFrame(clientSilenced = false, audible = true)
        assertTrue(later.stopCapture)

        scheduler.clearSilenceFuse()
        assertTrue(scheduler.plan(MicSituation(streaming = true)).captureAllowed)
    }

    @Test
    fun listeningIndicatorWaitsForAudibleFrameAndThenStaysLatchedForAttempt() {
        val scheduler = MicPlanScheduler()
        scheduler.beginCaptureAttempt()

        assertFalse(scheduler.onPcmFrame(false, audible = false).showListening)
        assertTrue(scheduler.onPcmFrame(false, audible = true).showListening)
        assertTrue(scheduler.onPcmFrame(false, audible = false).showListening)

        scheduler.beginCaptureAttempt()
        assertFalse(scheduler.onPcmFrame(false, audible = false).showListening)
    }

    @Test
    fun phase0StreamingInterruptionIsStickyButDoesNotDisableImmersiveCapture() {
        val scheduler = MicPlanScheduler()
        scheduler.reportStreamingInterruption()

        assertTrue(scheduler.isStreamingFuseTripped)
        assertEquals(
            MicBlockReason.PHASE0_STREAM_INTERRUPTED,
            scheduler.plan(MicSituation(streaming = true)).blockReason,
        )
        assertFalse(
            scheduler.plan(MicSituation(otherVoipCapture = true)).captureAllowed,
        )
        assertEquals(
            MicAudioSource.VOICE_COMMUNICATION,
            scheduler.plan(MicSituation(streaming = false)).source,
        )

        scheduler.clearStreamingInterruptionFuse()
        assertTrue(scheduler.plan(MicSituation(streaming = true)).captureAllowed)
    }

    @Test
    fun officeHoldReleaseSkipsVadAndOnlyAcceptsFinalCommandAfterRelease() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)

        assertTrue(office.beginHold(nowMs = 0L))
        assertFalse(office.beginHold(nowMs = 10L))
        val command = OfficeCommand("next", OfficeActionLevel.L1_REVERSIBLE)
        office.onFinalCommand(command, nowMs = 20L)
        assertTrue(office.currentState() is OfficeState.Holding)
        assertTrue(sent.isEmpty())

        assertTrue(office.releaseHold())
        assertFalse(office.releaseHold())
        assertTrue(office.currentState() is OfficeState.Recognizing)
        office.onFinalCommand(command, nowMs = 30L)
        val pending = office.currentState() as OfficeState.PendingUndo
        assertEquals(3_030L, pending.sendAtMs)
        assertTrue(sent.isEmpty())
    }

    @Test
    fun officeL1CanUndoUntil2999AndDispatchAtExactly3000() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)
        val command = OfficeCommand("send status", OfficeActionLevel.L1_REVERSIBLE)
        startPending(office, command)

        assertNull(office.dispatchDue(nowMs = 2_999L))
        assertEquals(1L, office.remainingUndoMs(nowMs = 2_999L))
        assertTrue(sent.isEmpty())

        assertEquals(command, office.dispatchDue(nowMs = 3_000L))
        assertEquals(listOf(command), sent)
        assertEquals(command, (office.currentState() as OfficeState.Sent).command)
        assertNull(office.dispatchDue(nowMs = 4_000L))
        assertFalse(office.undoPending() != null)
        assertEquals(1, sent.size)
    }

    @Test
    fun officeUndoCancelsWithoutSendingAndCannotBeRepeated() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)
        val command = OfficeCommand("reply okay", OfficeActionLevel.L1_REVERSIBLE)
        startPending(office, command)

        assertEquals(command, office.undoPending())
        assertTrue(office.currentState() is OfficeState.Cancelled)
        assertNull(office.undoPending())
        assertNull(office.dispatchDue(nowMs = 10_000L))
        assertTrue(sent.isEmpty())
    }

    @Test
    fun officeL2ApprovalAndExternalSendAreStronglyBlocked() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)
        val approval = OfficeCommand("approve login", OfficeActionLevel.L2_GESTURE_ONLY)
        office.beginHold()
        office.releaseHold()
        office.onFinalCommand(approval)

        val blocked = office.currentState() as OfficeState.Blocked
        assertEquals(OfficeBlockReason.L2_REQUIRES_GESTURE, blocked.reason)
        assertEquals("approve login", blocked.text)
        assertNull(office.dispatchDue(nowMs = 10_000L))
        assertNull(office.undoPending())
        assertTrue(sent.isEmpty())
    }

    @Test
    fun officeLocalReversibleActionExecutesImmediately() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)
        val command = OfficeCommand("next", OfficeActionLevel.LOCAL_REVERSIBLE)

        office.beginHold()
        office.releaseHold()
        office.onFinalCommand(command)

        assertEquals(listOf(command), sent)
        assertTrue(office.currentState() is OfficeState.Sent)
    }

    @Test
    fun officeBlankTranscriptAndCancelHoldNeverSend() {
        val sent = mutableListOf<OfficeCommand>()
        val office = WhisperOfficeModeController(onSend = sent::add)

        office.beginHold()
        office.releaseHold()
        office.onFinalCommand(OfficeCommand("   ", OfficeActionLevel.L1_REVERSIBLE))
        assertTrue(office.currentState() is OfficeState.Cancelled)

        office.beginHold()
        assertTrue(office.cancelHold())
        office.releaseHold()
        assertTrue(sent.isEmpty())
    }

    @Test
    fun officeMeetingModeBlocksNewHoldAndCancelsActiveRecognition() {
        val office = WhisperOfficeModeController()
        office.setGestureOnly(true, OfficeBlockReason.MAC_MEETING_ACTIVE)

        assertFalse(office.beginHold())
        assertEquals(
            OfficeBlockReason.MAC_MEETING_ACTIVE,
            (office.currentState() as OfficeState.Blocked).reason,
        )

        office.setGestureOnly(false)
        office.dismissBlocked()
        office.beginHold()
        assertTrue(office.setGestureOnly(true, OfficeBlockReason.MEETING_ACTIVE))
        assertTrue(office.currentState() is OfficeState.Blocked)
        assertFalse(office.releaseHold())
    }

    @Test
    fun officeNewHoldDoesNotReplacePendingUndo() {
        val office = WhisperOfficeModeController()
        startPending(office, OfficeCommand("first", OfficeActionLevel.L1_REVERSIBLE))

        assertFalse(office.beginHold())
        assertEquals("first", office.pendingCommand()?.text)
    }

    @Test
    fun cueCachePreloadsOnceAndPlaysWithoutLoaderOnHotPath() {
        var loads = 0
        val sink = FakeCueSink()
        val cache = VoiceCueCache<Int>(
            loader = { loads += 1; 42 },
            sink = sink,
            clock = { 500L },
        )

        val loaded = cache.preload(VoiceCues.LOCAL_CONFIRM)
        assertEquals(setOf(VoiceCues.LOCAL_CONFIRM.id), loaded)
        cache.preload(VoiceCues.LOCAL_CONFIRM)
        assertEquals(1, loads)
        assertEquals(VoiceCueState.Ready, cache.state.value)

        val result = cache.play(VoiceCues.LOCAL_CONFIRM, originAtMs = 110L)
        assertTrue(result.accepted)
        assertEquals(390L, result.feedbackLatencyMs)
        assertEquals(true, result.withinLocalFeedbackBudget)
        assertEquals(390L, cache.lastFeedbackLatencyMs())
        assertEquals(1, sink.played.size)
        assertTrue(cache.state.value is VoiceCueState.Playing)
    }

    @Test
    fun cueCacheMissFailsImmediatelyInsteadOfLoadingDuringPlayback() {
        var loads = 0
        val sink = FakeCueSink()
        val cache = VoiceCueCache<Int>(loader = { loads += 1; 1 }, sink = sink)

        val result = cache.play(VoiceCues.HUB_CONFIRM)

        assertFalse(result.accepted)
        assertEquals(VoiceCueMissReason.NOT_PRELOADED, result.missReason)
        assertEquals(0, loads)
        assertTrue(sink.played.isEmpty())
        assertEquals(
            VoiceCueMissReason.NOT_PRELOADED,
            (cache.state.value as VoiceCueState.Missed).reason,
        )
    }

    @Test
    fun cueCacheIgnoresStaleCompletionAndStopInvalidatesGeneration() {
        val sink = FakeCueSink()
        val cache = VoiceCueCache<Int>(loader = { 1 }, sink = sink)
        cache.preload(VoiceCues.LOCAL_CONFIRM, VoiceCues.CANCEL)

        val first = cache.play(VoiceCues.LOCAL_CONFIRM)
        val second = cache.play(VoiceCues.CANCEL)
        cache.onPlaybackFinished(first.generation)
        assertEquals(second.generation, (cache.state.value as VoiceCueState.Playing).generation)

        cache.stopPlayback()
        assertEquals(1, sink.stopCount)
        cache.onPlaybackFinished(second.generation)
        assertEquals(VoiceCueState.Ready, cache.state.value)

        val third = cache.play(VoiceCues.LOCAL_CONFIRM)
        cache.onPlaybackFinished(third.generation)
        assertEquals(VoiceCueState.Ready, cache.state.value)
    }

    @Test
    fun cueCacheReportsPlaybackFailureAndReleaseClearsHandles() {
        val sink = FakeCueSink().apply { playResult = false }
        val cache = VoiceCueCache<Int>(loader = { 7 }, sink = sink)
        cache.preload(VoiceCues.LOCAL_CONFIRM)

        val result = cache.play(VoiceCues.LOCAL_CONFIRM)
        assertFalse(result.accepted)
        assertEquals(VoiceCueMissReason.PLAYBACK_FAILED, result.missReason)

        cache.release()
        assertEquals(VoiceCueState.Idle, cache.state.value)
        assertTrue(cache.loadedCueIds().isEmpty())
        assertEquals(1, sink.stopCount)
    }

    @Test
    fun bargeInRequires300msContinuousVoiceAfter300msPlaybackGuard() {
        val events = mutableListOf<BargeInEvent>()
        val controller = BargeInController(onInterrupt = events::add)
        controller.startPlayback(generation = 9, streaming = false, startedAtMs = 0L)

        assertNull(controller.onVoiceFrame(true, nowMs = 299L))
        assertEquals(BargeInMode.LISTENING, controller.state.value)
        assertNull(controller.onVoiceFrame(true, nowMs = 300L))
        assertEquals(BargeInMode.SPEECH_PENDING, controller.state.value)
        assertNull(controller.onVoiceFrame(true, nowMs = 599L))
        assertEquals(BargeInMode.SPEECH_PENDING, controller.state.value)

        val event = controller.onVoiceFrame(true, nowMs = 600L)
        requireNotNull(event)
        assertEquals(BargeInTrigger.VOICE, event.trigger)
        assertEquals(9L, event.playbackGeneration)
        assertEquals(600L, event.atMs)
        assertEquals(BargeInMode.INTERRUPTED, controller.state.value)

        assertNull(controller.onVoiceFrame(true, nowMs = 900L))
        assertNull(controller.onGestureInterrupt(nowMs = 901L))
        assertEquals(1, events.size)
    }

    @Test
    fun bargeInVoiceGapResetsContinuousDuration() {
        val controller = BargeInController()
        controller.startPlayback(generation = 1, streaming = false, startedAtMs = 0L)

        controller.onVoiceFrame(true, nowMs = 300L)
        controller.onVoiceFrame(true, nowMs = 500L)
        controller.onVoiceFrame(false, nowMs = 550L)
        assertEquals(BargeInMode.LISTENING, controller.state.value)

        assertNull(controller.onVoiceFrame(true, nowMs = 700L))
        assertNull(controller.onVoiceFrame(true, nowMs = 999L))
        assertNotNull(controller.onVoiceFrame(true, nowMs = 1_000L))
    }

    @Test
    fun bargeInStreamingAndMissingAecDegradeToGestureOnly() {
        val voiceEvents = mutableListOf<BargeInEvent>()
        val streaming = BargeInController(onInterrupt = voiceEvents::add)
        streaming.startPlayback(generation = 2, streaming = true, startedAtMs = 0L)

        assertNull(streaming.onVoiceFrame(true, nowMs = 1_000L))
        assertEquals(BargeInMode.GESTURE_ONLY, streaming.state.value)
        val gesture = streaming.onGestureInterrupt(nowMs = 1_001L)
        assertEquals(BargeInTrigger.GESTURE, gesture?.trigger)
        assertEquals(1, voiceEvents.size)

        val noAec = BargeInController()
        noAec.startPlayback(
            generation = 3,
            streaming = false,
            hardwareAecAvailable = false,
            startedAtMs = 0L,
        )
        assertNull(noAec.onVoiceFrame(true, nowMs = 1_000L))
        assertEquals(BargeInMode.GESTURE_ONLY, noAec.state.value)
    }

    @Test
    fun bargeInGestureWorksDuringGuardAndPlaybackFinishIsGenerationChecked() {
        val controller = BargeInController()
        controller.startPlayback(generation = 4, streaming = false, startedAtMs = 100L)

        val gesture = controller.onGestureInterrupt(nowMs = 150L)
        assertNotNull(gesture)
        controller.stopPlayback()
        assertEquals(BargeInMode.IDLE, controller.state.value)

        controller.startPlayback(generation = 5, streaming = false, startedAtMs = 200L)
        controller.onPlaybackFinished(generation = 4)
        assertEquals(BargeInMode.LISTENING, controller.state.value)
        controller.onPlaybackFinished(generation = 5)
        assertEquals(BargeInMode.IDLE, controller.state.value)
        assertNull(controller.onGestureInterrupt(nowMs = 300L))
    }

    private fun startPending(controller: WhisperOfficeModeController, command: OfficeCommand) {
        controller.beginHold(nowMs = 0L)
        controller.releaseHold()
        controller.onFinalCommand(command, nowMs = 0L)
        assertTrue(controller.currentState() is OfficeState.PendingUndo)
    }

    private class FakeCueSink : VoiceCueSink<Int> {
        val played = mutableListOf<Pair<VoiceCueSpec, Int>>()
        var playResult = true
        var stopCount = 0

        override fun play(cue: VoiceCueSpec, handle: Int): Boolean {
            played += cue to handle
            return playResult
        }

        override fun stop() {
            stopCount += 1
        }
    }
}
