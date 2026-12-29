package persona.spacepro

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.PhoneToolCall
import persona.core.contracts.api.PhoneToolResult
import persona.core.contracts.api.PhoneToolSpec
import persona.core.contracts.api.PhoneToolsTransport
import persona.spacepro.headset.HeadsetActionResult
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetLocalCommand
import persona.spacepro.headset.HeadsetLocalCommandMatcher
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetPhoneTool
import persona.spacepro.headset.HeadsetPhoneToolsBridge
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.platform.BacklogPresentation
import persona.spacepro.platform.HeadsetPendingCard
import persona.spacepro.platform.PendingCardKind
import persona.spacepro.platform.SpatialWearLifecycleStateMachine
import persona.spacepro.platform.WearEffect
import persona.spacepro.platform.WearEvent
import persona.spacepro.platform.WearPhase
import persona.spacepro.platform.WearingStateReport

class SpatialHubServiceAndHeadsetToolsTest {
    // ---------------------------------------------------------------- state machine

    private class WearFixture {
        var now: Long = 1_000_000L
        val machine = SpatialWearLifecycleStateMachine { now }

        fun event(event: WearEvent, at: Long = now): List<WearEffect> {
            now = at
            return machine.onEvent(event)
        }

        fun tick(at: Long): List<WearEffect> {
            now = at
            return machine.onTick()
        }

        fun startWearingOnHead(at: Long = now): List<WearEffect> =
            event(WearEvent.ScreenOn, at) + event(WearEvent.ConnectionChanged(true), at)
    }

    private inline fun <reified T : WearEffect> List<WearEffect>.effect(): T? =
        filterIsInstance<T>().firstOrNull()

    private fun List<WearEffect>.reports(): List<WearingStateReport> = buildList {
        for (effect in this@reports) {
            when (effect) {
                is WearEffect.PublishWearingState -> add(effect.report)
                is WearEffect.SendWearingHeartbeat -> add(effect.report)
                else -> Unit
            }
        }
    }

    @Test
    fun bootWithScreenOnAndConnectionOnlineEntersWearingOnlineAndPublishesOnHead() {
        val fixture = WearFixture()
        val base = fixture.now
        val effects = fixture.startWearingOnHead(base)

        assertEquals(WearPhase.WearingOnline, fixture.machine.phase)
        assertTrue(fixture.machine.canPresent)
        val report = effects.reports().single()
        assertEquals("on_head", report.state)
        assertTrue(report.canPresent)
        assertEquals(1L, report.seq)
        assertEquals(45_000L, report.ttlMs)
        assertEquals(15_000L, effects.effect<WearEffect.ScheduleWearingHeartbeat>()?.intervalMs)
        assertEquals(base + 15_000L, fixture.machine.nextDeadlineMs())
    }

    @Test
    fun bootWithScreenOffEntersScreenOffSleepAndChargingKeepsItNotWearing() {
        val fixture = WearFixture()
        val effects = fixture.event(WearEvent.ScreenOff, 5_000L)

        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)
        assertFalse(fixture.machine.canPresent)
        val report = effects.reports().single()
        assertEquals("unknown", report.state)
        assertFalse(report.canPresent)
        assertNull(fixture.machine.nextDeadlineMs())

        // Charging keeps the connection alive while off head, but the headset is still not wearing.
        assertTrue(fixture.event(WearEvent.ChargingChanged(true), 6_000L).isEmpty())
        assertTrue(fixture.machine.isCharging)
        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)
        assertFalse(fixture.machine.canPresent)
        assertTrue(fixture.event(WearEvent.ConnectionChanged(true), 7_000L).isEmpty())
        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)

        // Re-wearing from sleep always re-checks instead of trusting the old connection.
        val rewear = fixture.event(WearEvent.ScreenOn, 20_000L)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        assertNotNull(rewear.effect<WearEffect.DisplayCachedChecking>())
        assertNotNull(rewear.effect<WearEffect.ProbeExistingConnection>())
    }

    @Test
    fun startingStaysStartingUntilBothScreenOnAndConnectionReady() {
        val fixture = WearFixture()
        assertTrue(fixture.event(WearEvent.ScreenOn, 1_000L).isEmpty())
        assertEquals(WearPhase.Starting, fixture.machine.phase)

        val effects = fixture.event(WearEvent.ConnectionChanged(true), 2_000L)
        assertEquals(WearPhase.WearingOnline, fixture.machine.phase)
        assertEquals("on_head", effects.reports().single().state)

        // Connection going away while wearing goes back through reconnect checks.
        val reconnect = fixture.event(WearEvent.ConnectionChanged(false), 3_000L)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        assertFalse(fixture.machine.canPresent)
        val offlineReport = reconnect.reports().single()
        assertEquals("on_head", offlineReport.state)
        assertFalse(offlineReport.canPresent)
        assertEquals(800L, reconnect.effect<WearEffect.ProbeExistingConnection>()?.timeoutMs)
    }

    @Test
    fun wearingHeartbeatFiresEvery15SecondsWith45SecondTtlAndMonotonicSeq() {
        val fixture = WearFixture()
        val base = 2_000_000L
        fixture.startWearingOnHead(base)

        assertTrue(fixture.tick(base + 14_999L).effect<WearEffect.SendWearingHeartbeat>() == null)
        val first = fixture.tick(base + 15_000L).effect<WearEffect.SendWearingHeartbeat>()
        assertNotNull(first)
        assertEquals("on_head", first!!.report.state)
        assertTrue(first.report.canPresent)
        assertEquals(45_000L, first.report.ttlMs)
        assertEquals(2L, first.report.seq)
        assertEquals(base + 30_000L, fixture.machine.nextDeadlineMs())

        val second = fixture.tick(base + 30_000L).effect<WearEffect.SendWearingHeartbeat>()!!
        assertEquals(3L, second.report.seq)
        assertTrue(second.report.seq > first.report.seq)
        assertEquals(15_000L, SpatialWearLifecycleStateMachine.HEARTBEAT_INTERVAL_MS)
        assertEquals(45_000L, SpatialWearLifecycleStateMachine.HEARTBEAT_TTL_MS)
    }

    @Test
    fun screenOffWaits10SecondsThenUsesAtMost3SecondWakeLockToSendOffHead() {
        val fixture = WearFixture()
        val base = 3_000_000L
        fixture.startWearingOnHead(base)
        val screenOffAt = base + 5_000L
        val justRemoved = fixture.event(WearEvent.ScreenOff, screenOffAt)

        assertEquals(WearPhase.JustRemoved, fixture.machine.phase)
        assertFalse(fixture.machine.canPresent)
        assertNotNull(justRemoved.effect<WearEffect.CancelWearingHeartbeat>())
        assertEquals("unknown", justRemoved.reports().single().state)
        assertFalse(justRemoved.reports().single().canPresent)
        assertNull("off_head must wait for the 10 s delay", justRemoved.reports().firstOrNull { it.state == "off_head" })
        assertEquals(screenOffAt + 10_000L, fixture.machine.nextDeadlineMs())

        assertTrue(fixture.tick(screenOffAt + 9_999L).isEmpty())
        assertEquals(WearPhase.JustRemoved, fixture.machine.phase)

        val handoff = fixture.tick(screenOffAt + 10_000L)
        val wakeLock = handoff.effect<WearEffect.AcquireShortWakeLock>()
        assertNotNull(wakeLock)
        assertEquals(3_000L, wakeLock!!.timeoutMs)
        assertTrue(wakeLock.timeoutMs <= 3_000L)
        val offHead = handoff.reports().single()
        assertEquals("off_head", offHead.state)
        assertFalse(offHead.canPresent)
        assertNotNull(handoff.effect<WearEffect.ReleaseLocalReminders>())
        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)
        assertFalse(fixture.machine.canPresent)
        assertEquals(screenOffAt + 10_000L + 3_000L, fixture.machine.nextDeadlineMs())

        // The wake lock lease ends at 3 s at the latest.
        assertTrue(fixture.tick(screenOffAt + 10_000L + 2_999L).isEmpty())
        val release = fixture.tick(screenOffAt + 10_000L + 3_000L)
        assertNotNull(release.effect<WearEffect.ReleaseWakeLock>())
        assertNull(fixture.machine.nextDeadlineMs())

        assertEquals(10_000L, SpatialWearLifecycleStateMachine.SCREEN_OFF_HANDOFF_DELAY_MS)
        assertEquals(3_000L, SpatialWearLifecycleStateMachine.SHORT_WAKE_LOCK_MS)
        assertTrue(SpatialWearLifecycleStateMachine.REWEAR_FAST_WINDOW_MS <= 3_000L)
    }

    @Test
    fun rewearWithinFastWindowShowsDisabledLocalCacheWithin100msAndAlignsWithin800ms() {
        val fixture = WearFixture()
        val base = 4_000_000L
        fixture.startWearingOnHead(base)
        fixture.event(WearEvent.PendingCardsFetched(listOf(HeadsetPendingCard("c1", PendingCardKind.Decision))), base + 100L)
        fixture.event(WearEvent.ScreenOff, base + 1_000L)

        val rewearAt = base + 1_000L + 2_500L
        val checking = fixture.event(WearEvent.ScreenOn, rewearAt)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        assertTrue(fixture.machine.isCheckingLocalCache())
        val cache = checking.effect<WearEffect.DisplayCachedChecking>()
        assertNotNull(cache)
        assertTrue(cache!!.disabled)
        assertEquals(100L, cache.mustRenderWithinMs)
        assertEquals(listOf("c1"), cache.cards.map { it.id })
        assertEquals(800L, checking.effect<WearEffect.ProbeExistingConnection>()?.timeoutMs)
        assertNotNull(checking.effect<WearEffect.FetchPendingCards>())
        assertNull("off_head must not be sent when the screen comes back quickly", checking.reports().firstOrNull { it.state == "off_head" })
        assertFalse(fixture.machine.canPresent)

        val aligned = fixture.event(
            WearEvent.CardsAligned(listOf(HeadsetPendingCard("c1", PendingCardKind.Decision))),
            rewearAt + 500L,
        )
        assertEquals(WearPhase.WearingOnline, fixture.machine.phase)
        assertTrue(fixture.machine.canPresent)
        assertFalse(fixture.machine.isCheckingLocalCache())
        assertNotNull(aligned.effect<WearEffect.CancelLocalChecking>())
        val presentation = aligned.effect<WearEffect.PresentPendingCards>()?.presentation
        assertTrue(presentation is BacklogPresentation.Individual)
        assertEquals(listOf("c1"), (presentation as BacklogPresentation.Individual).cards.map { it.id })
        val onHead = aligned.reports().single()
        assertEquals("on_head", onHead.state)
        assertTrue(onHead.canPresent)
        assertEquals(rewearAt + 500L + 15_000L, fixture.machine.nextDeadlineMs())
    }

    @Test
    fun probeTimeoutAt800msRequestsRebuildAndThenFullAlignment() {
        val fixture = WearFixture()
        val base = 5_000_000L
        fixture.startWearingOnHead(base)
        fixture.event(WearEvent.ScreenOff, base + 1_000L)
        val rewearAt = base + 2_000L
        fixture.event(WearEvent.ScreenOn, rewearAt)

        assertTrue(fixture.tick(rewearAt + 799L).effect<WearEffect.RebuildConnection>() == null)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        assertEquals(rewearAt + 800L, fixture.machine.nextDeadlineMs())

        val timeout = fixture.tick(rewearAt + 800L)
        assertEquals(
            SpatialWearLifecycleStateMachine.PROBE_TIMEOUT_REASON,
            timeout.effect<WearEffect.RebuildConnection>()?.reason,
        )
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        assertTrue(fixture.machine.isCheckingLocalCache())
        assertNull(fixture.machine.nextDeadlineMs())

        // ProbeFailed after the timeout must not request a second rebuild.
        assertTrue(fixture.event(WearEvent.ProbeFailed, rewearAt + 900L).isEmpty())

        val cards = listOf(HeadsetPendingCard("c1", PendingCardKind.Decision))
        val aligned = fixture.event(WearEvent.CardsAligned(cards), rewearAt + 1_500L)
        assertEquals(WearPhase.WearingOnline, fixture.machine.phase)
        assertNotNull(aligned.effect<WearEffect.CancelLocalChecking>())
        assertNotNull(aligned.effect<WearEffect.PresentPendingCards>())
    }

    @Test
    fun probeFailedBeforeTimeoutRequestsRebuildImmediately() {
        val fixture = WearFixture()
        fixture.startWearingOnHead(6_000_000L)
        fixture.event(WearEvent.ConnectionChanged(false), 6_001_000L)
        val effects = fixture.event(WearEvent.ProbeFailed, 6_001_100L)
        assertEquals(
            SpatialWearLifecycleStateMachine.PROBE_FAILED_REASON,
            effects.effect<WearEffect.RebuildConnection>()?.reason,
        )
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
    }

    @Test
    fun rewearAfterOffHeadStillAlignsAndDeliversPendingCardsOnceOnline() {
        val fixture = WearFixture()
        val base = 7_000_000L
        fixture.startWearingOnHead(base)
        fixture.event(
            WearEvent.PendingCardsFetched(
                listOf(
                    HeadsetPendingCard("a", PendingCardKind.Decision),
                    HeadsetPendingCard("b", PendingCardKind.Completed),
                ),
            ),
            base + 10L,
        )
        val screenOffAt = base + 1_000L
        fixture.event(WearEvent.ScreenOff, screenOffAt)
        fixture.tick(screenOffAt + 10_000L)
        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)

        val rewearAt = screenOffAt + 25_000L
        val reworn = fixture.event(WearEvent.ScreenOn, rewearAt)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)
        val cache = reworn.effect<WearEffect.DisplayCachedChecking>()
        assertNotNull(cache)
        assertTrue(cache!!.disabled)
        assertEquals(100L, cache.mustRenderWithinMs)
        assertEquals(listOf("a", "b"), cache.cards.map { it.id })
        assertTrue(reworn.reports().isEmpty())

        val cards = listOf(
            HeadsetPendingCard("a", PendingCardKind.Decision),
            HeadsetPendingCard("b", PendingCardKind.Completed),
        )
        val aligned = fixture.event(WearEvent.CardsAligned(cards), rewearAt + 400L)
        assertEquals(WearPhase.WearingOnline, fixture.machine.phase)
        assertTrue(aligned.reports().single().canPresent)
        val presentation = aligned.effect<WearEffect.PresentPendingCards>()?.presentation
        assertEquals(BacklogPresentation.Individual(cards), presentation)
    }

    @Test
    fun backlogOverThreeCollapsesIntoOneSummaryCard() {
        val fixture = WearFixture()
        val cards = buildList {
            add(HeadsetPendingCard("d1", PendingCardKind.Decision))
            add(HeadsetPendingCard("d2", PendingCardKind.Decision))
            repeat(5) { index -> add(HeadsetPendingCard("c$index", PendingCardKind.Completed)) }
        }
        val presentation = fixture.machine.backlogPresentation(cards, 42 * 60_000L)
        assertTrue(presentation is BacklogPresentation.Summary)
        val summary = (presentation as BacklogPresentation.Summary).summary
        assertEquals("离开 42 分钟：2 件要你决定，5 件已完成", summary.displayText)
        assertEquals(42 * 60_000L, summary.awayDurationMs)
        assertEquals(7, summary.totalCount)
        assertEquals(2, summary.decisionCount)
        assertEquals(5, summary.completedCount)
        assertEquals(0, summary.otherCount)

        // Exactly 3 stays individual and keeps the hub order.
        val three = cards.take(3)
        val individual = fixture.machine.backlogPresentation(three, 42 * 60_000L)
        assertEquals(BacklogPresentation.Individual(three), individual)

        // A 4-card backlog is already summarised.
        val four = cards.take(4)
        assertEquals(3, SpatialWearLifecycleStateMachine.BACKLOG_SUMMARY_THRESHOLD)
        assertTrue(fixture.machine.backlogPresentation(four, 42 * 60_000L) is BacklogPresentation.Summary)

        // Alignment uses the same summary rule when the headset comes back online.
        fixture.startWearingOnHead(8_000_000L)
        fixture.event(WearEvent.ConnectionChanged(false), 8_001_000L)
        val aligned = fixture.event(WearEvent.CardsAligned(cards), 8_001_000L + 42 * 60_000L)
        val alignedPresentation = aligned.effect<WearEffect.PresentPendingCards>()?.presentation
        assertTrue(alignedPresentation is BacklogPresentation.Summary)
        assertEquals(
            "离开 42 分钟：2 件要你决定，5 件已完成",
            (alignedPresentation as BacklogPresentation.Summary).summary.displayText,
        )
    }

    @Test
    fun screenOffDuringReconnectStillHandsOffAfter10Seconds() {
        val fixture = WearFixture()
        val base = 9_000_000L
        fixture.startWearingOnHead(base)
        fixture.event(WearEvent.ConnectionChanged(false), base + 1_000L)
        assertEquals(WearPhase.ReconnectingSync, fixture.machine.phase)

        val screenOffAt = base + 1_500L
        fixture.event(WearEvent.ScreenOff, screenOffAt)
        assertEquals(WearPhase.JustRemoved, fixture.machine.phase)
        val handoff = fixture.tick(screenOffAt + 10_000L)
        assertEquals("off_head", handoff.reports().single().state)
        assertEquals(WearPhase.ScreenOffSleep, fixture.machine.phase)
    }

    @Test
    fun seqIncrementsMonotonicallyAcrossReportsAndHeartbeats() {
        val fixture = WearFixture()
        val base = 10_000_000L
        val seqs = mutableListOf<Long>()
        seqs += fixture.startWearingOnHead(base).reports().map { it.seq }
        seqs += fixture.tick(base + 15_000L).reports().map { it.seq }
        seqs += fixture.event(WearEvent.ScreenOff, base + 20_000L).reports().map { it.seq }
        seqs += fixture.tick(base + 20_000L + 10_000L).reports().map { it.seq }
        assertEquals(listOf(1L, 2L, 3L, 4L), seqs)
        assertTrue(seqs.zipWithNext().all { (left, right) -> right == left + 1L })
    }

    // ---------------------------------------------------------------- local command matcher

    @Test
    fun volumeAndBrightnessCommandsMatchWholeSentences() {
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("音量调到30"))
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("音量调到 30%"))
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("把音量调到30%"))
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("音量调到百分之三十"))
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("请把音量调到30。"))
        assertEquals(HeadsetLocalCommand.SetVolume(100), HeadsetLocalCommandMatcher.match("音量调到最大"))
        assertEquals(HeadsetLocalCommand.SetVolume(0), HeadsetLocalCommandMatcher.match("静音"))
        assertEquals(HeadsetLocalCommand.AdjustVolume(10), HeadsetLocalCommandMatcher.match("音量调大"))
        assertEquals(HeadsetLocalCommand.AdjustVolume(-10), HeadsetLocalCommandMatcher.match("调低音量"))
        assertEquals(HeadsetLocalCommand.SetVolume(30), HeadsetLocalCommandMatcher.match("音量调到３０"))

        assertEquals(HeadsetLocalCommand.SetBrightness(50), HeadsetLocalCommandMatcher.match("亮度调到50"))
        assertEquals(HeadsetLocalCommand.SetBrightness(60), HeadsetLocalCommandMatcher.match("把亮度调到百分之六十"))
        assertEquals(HeadsetLocalCommand.SetBrightness(20), HeadsetLocalCommandMatcher.match("屏幕亮度调到20"))
        assertEquals(HeadsetLocalCommand.SetBrightness(100), HeadsetLocalCommandMatcher.match("亮度调到最大"))
        assertEquals(HeadsetLocalCommand.AdjustBrightness(10), HeadsetLocalCommandMatcher.match("亮度调高"))
        assertEquals(HeadsetLocalCommand.AdjustBrightness(-10), HeadsetLocalCommandMatcher.match("调暗屏幕"))
    }

    @Test
    fun statusNetworkStreamingMediaAndAppCommandsMatchWholeSentences() {
        assertEquals(HeadsetLocalCommand.QueryBattery, HeadsetLocalCommandMatcher.match("还有多少电"))
        assertEquals(HeadsetLocalCommand.QueryBattery, HeadsetLocalCommandMatcher.match("电量多少"))
        assertEquals(HeadsetLocalCommand.QueryBattery, HeadsetLocalCommandMatcher.match("看看电量"))
        assertEquals(HeadsetLocalCommand.QueryNetwork, HeadsetLocalCommandMatcher.match("网络状态"))
        assertEquals(HeadsetLocalCommand.QueryNetwork, HeadsetLocalCommandMatcher.match("现在什么网络"))
        assertEquals(HeadsetLocalCommand.QueryNetwork, HeadsetLocalCommandMatcher.match("连的什么网"))

        assertEquals(HeadsetLocalCommand.SwitchStreaming, HeadsetLocalCommandMatcher.match("切到串流"))
        assertEquals(HeadsetLocalCommand.SwitchStreaming, HeadsetLocalCommandMatcher.match("打开串流"))
        assertEquals(HeadsetLocalCommand.SwitchStreaming, HeadsetLocalCommandMatcher.match("切换到电脑"))

        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Play),
            HeadsetLocalCommandMatcher.match("播放"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Play),
            HeadsetLocalCommandMatcher.match("继续播放"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Pause),
            HeadsetLocalCommandMatcher.match("暂停"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Toggle),
            HeadsetLocalCommandMatcher.match("播放/暂停"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Next),
            HeadsetLocalCommandMatcher.match("下一首"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Previous),
            HeadsetLocalCommandMatcher.match("上一首"),
        )
        assertEquals(
            HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Stop),
            HeadsetLocalCommandMatcher.match("停止播放"),
        )

        assertEquals(
            HeadsetLocalCommand.OpenApp(HeadsetAppTarget.Feishu),
            HeadsetLocalCommandMatcher.match("打开飞书"),
        )
        assertEquals(
            HeadsetLocalCommand.OpenApp(HeadsetAppTarget.Browser),
            HeadsetLocalCommandMatcher.match("打开 浏览器"),
        )
        assertEquals(
            HeadsetLocalCommand.OpenApp(HeadsetAppTarget.Feishu),
            HeadsetLocalCommandMatcher.match("open feishu"),
        )
    }

    @Test
    fun compoundNegatedReportedAndUnknownSentencesNeverMatchLocally() {
        val mustGoToHub = listOf(
            "把音量调到30然后打开飞书",
            "打开飞书发给张三",
            "音量调到30，再打开飞书",
            "音量调到30给张三听",
            "打开飞书，打开浏览器",
            "不要调音量",
            "别把音量调到30",
            "他说音量调到30",
            "帮我给张三发消息",
            "音量调到30好吗",
            "音量调到哪",
            "音量调到三十左右",
            "音量调到150",
            "播放周杰伦的歌",
            "打开张三的聊天",
            "打开微信",
            "打开飞书吧",
            "volume 30 then open feishu",
            "set volume 30 and open feishu",
            "今天天气怎么样",
            "随便说点什么",
            "",
            "   ",
        )
        for (sentence in mustGoToHub) {
            assertNull("Expected hub routing for: $sentence", HeadsetLocalCommandMatcher.match(sentence))
        }
    }

    // ---------------------------------------------------------------- tools: catalog, switches, readback

    private class FakeHeadsetBackend : HeadsetLocalActionBackend {
        var status = HeadsetStatusSnapshot(
            batteryPercent = 82,
            charging = true,
            mediaVolumePercent = 40,
            brightnessPercent = 60,
            networkType = "wifi",
        )
        var mediaVolume: Int? = 40
        var brightness: Int? = 60
        var volumeReadbackFailure: Boolean = false
        var volumeReadbackOffset: Int = 0
        var brightnessReadbackFailure: Boolean = false
        var foregroundApp: HeadsetAppTarget? = null
        var streamingActive: Boolean? = null
        var playbackState: String? = "paused"
        var timerId: String? = "timer-1"
        var activeTimerEndsAtMs: Long? = 1_800_000L
        var latestScreenshot: HeadsetScreenshot? = HeadsetScreenshot("shot-7", 123_456L, "/sdcard/Pictures/latest.png")
        var echoSettings: Boolean = true
        var openSettingsSection: HeadsetSettingsSection? = null

        val calls = mutableListOf<String>()
        val setVolumes = mutableListOf<Int>()
        val setBrightnesses = mutableListOf<Int>()

        override suspend fun readStatus(): HeadsetStatusSnapshot = status

        override suspend fun setMediaVolume(percent: Int) {
            calls += "setVolume:$percent"
            setVolumes += percent
            mediaVolume = percent
        }

        override suspend fun readMediaVolume(): Int? =
            if (volumeReadbackFailure) null else mediaVolume?.plus(volumeReadbackOffset)

        override suspend fun setBrightness(percent: Int) {
            calls += "setBrightness:$percent"
            setBrightnesses += percent
            brightness = percent
        }

        override suspend fun readBrightness(): Int? = if (brightnessReadbackFailure) null else brightness

        override suspend fun launchApp(target: HeadsetAppTarget) {
            calls += "launchApp:${target.id}"
        }

        override suspend fun readForegroundApp(): HeadsetAppTarget? = foregroundApp

        override suspend fun launchStreaming() {
            calls += "launchStreaming"
        }

        override suspend fun readStreamingActive(): Boolean? = streamingActive

        override suspend fun mediaControl(action: HeadsetMediaAction) {
            calls += "media:${action.wire}"
        }

        override suspend fun readPlaybackState(): String? = playbackState

        override suspend fun startTimer(durationSeconds: Long, label: String?): String? {
            calls += "timer:$durationSeconds:${label.orEmpty()}"
            return timerId
        }

        override suspend fun readActiveTimerEndsAtMs(): Long? = activeTimerEndsAtMs

        override suspend fun readLatestScreenshot(): HeadsetScreenshot? = latestScreenshot

        override suspend fun openSettings(section: HeadsetSettingsSection) {
            calls += "settings:${section.wire}"
            openSettingsSection = if (echoSettings) section else null
        }

        override suspend fun readOpenSettingsSection(): HeadsetSettingsSection? = openSettingsSection
    }

    private class FakeTransport : PhoneToolsTransport {
        data class Registration(
            val deviceId: String,
            val deviceName: String,
            val simulator: Boolean,
            val tools: List<PhoneToolSpec>,
        )

        val registrations = mutableListOf<Registration>()
        val results = mutableListOf<Pair<String, PhoneToolResult>>()

        override val calls: Flow<PhoneToolCall> = emptyFlow()

        override fun discardPending() = Unit

        override fun register(
            deviceId: String,
            deviceName: String,
            simulator: Boolean,
            tools: List<PhoneToolSpec>,
        ): Boolean {
            registrations += Registration(deviceId, deviceName, simulator, tools)
            return true
        }

        override fun result(callId: String, result: PhoneToolResult): Boolean {
            results += callId to result
            return true
        }
    }

    private fun PhoneToolResult.textValue(): String =
        (content.firstOrNull() as? JsonObject)?.get("text")?.let { (it as? JsonPrimitive)?.content }.orEmpty()

    private fun bridgeWithAllTools(
        registry: HeadsetLocalActionRegistry,
        transport: FakeTransport,
    ): HeadsetPhoneToolsBridge = HeadsetPhoneToolsBridge(registry, transport).apply {
        setMasterEnabled(true)
        for (tool in HeadsetPhoneTool.entries) setToolEnabled(tool, true)
    }

    @Test
    fun catalogExposesExactlyEightPrefixedHeadsetToolsWithExpectedSchemas() {
        val registry = HeadsetLocalActionRegistry(FakeHeadsetBackend())
        val specs = registry.allSpecs
        val expected = setOf(
            "phone_headset_status",
            "phone_headset_volume_set",
            "phone_headset_brightness_set",
            "phone_headset_app_open",
            "phone_headset_media_control",
            "phone_headset_timer_start",
            "phone_headset_screenshot_latest",
            "phone_headset_settings_open",
        )
        assertEquals(8, specs.size)
        assertEquals(expected, specs.map { it.name }.toSet())
        assertTrue(specs.all { it.name.startsWith("phone_headset_") })
        assertEquals(8, specs.map { it.name }.distinct().size)

        // Never collide with a generic phone tool name that could be merged with the iPhone.
        val genericPhoneNames = setOf(
            "phone_device_info",
            "phone_volume_set",
            "phone_brightness_set",
            "phone_app_open",
            "phone_media_control",
            "phone_timer_start",
            "phone_screenshot_latest",
            "phone_settings_open",
        )
        assertTrue(specs.none { it.name in genericPhoneNames })

        val byName = specs.associateBy { it.name }
        fun required(name: String): List<String> {
            val schema = byName.getValue(name).inputSchema
            val array = schema["required"] as? JsonArray ?: return emptyList()
            return array.map { (it as JsonPrimitive).content }
        }
        for (spec in specs) {
            val wire = spec.toWire()
            assertEquals(spec.name, (wire["name"] as JsonPrimitive).content)
            assertTrue((wire["description"] as JsonPrimitive).content.isNotBlank())
            val schema = wire["input_schema"] as JsonObject
            assertEquals("object", (schema["type"] as JsonPrimitive).content)
        }
        assertEquals(listOf("percent"), required("phone_headset_volume_set"))
        assertEquals(listOf("percent"), required("phone_headset_brightness_set"))
        assertEquals(listOf("app"), required("phone_headset_app_open"))
        assertEquals(listOf("action"), required("phone_headset_media_control"))
        assertEquals(listOf("duration_seconds"), required("phone_headset_timer_start"))
        assertEquals(listOf("section"), required("phone_headset_settings_open"))
        assertEquals(emptyList<String>(), required("phone_headset_status"))
        assertEquals(emptyList<String>(), required("phone_headset_screenshot_latest"))
    }

    @Test
    fun masterAndPerToolSwitchesDefaultOffAndEnableEachToolIndependently() {
        assertEquals(false, HeadsetToolSwitches().masterEnabled)
        assertTrue(HeadsetToolSwitches().enabledTools.isEmpty())

        val registry = HeadsetLocalActionRegistry(FakeHeadsetBackend())
        val transport = FakeTransport()
        val bridge = HeadsetPhoneToolsBridge(registry, transport)

        assertFalse(bridge.switches.masterEnabled)
        assertTrue(bridge.enabledSpecs().isEmpty())
        assertTrue(bridge.register("headset-1", "PICO Space Pro"))
        assertTrue(transport.registrations.single().tools.isEmpty())

        // A per-tool switch alone does not enable anything while the master switch is off.
        bridge.setToolEnabled(HeadsetPhoneTool.VolumeSet, true)
        assertTrue(bridge.enabledSpecs().isEmpty())

        bridge.setMasterEnabled(true)
        assertEquals(listOf("phone_headset_volume_set"), bridge.enabledSpecs().map { it.name })

        bridge.setToolEnabled(HeadsetPhoneTool.Status, true)
        assertEquals(
            setOf("phone_headset_volume_set", "phone_headset_status"),
            bridge.enabledSpecs().map { it.name }.toSet(),
        )
        bridge.setToolEnabled(HeadsetPhoneTool.VolumeSet, false)
        assertEquals(listOf("phone_headset_status"), bridge.enabledSpecs().map { it.name })

        transport.registrations.clear()
        assertTrue(bridge.register("headset-1", "PICO Space Pro", simulator = false))
        val registration = transport.registrations.single()
        assertEquals("headset-1", registration.deviceId)
        assertEquals("PICO Space Pro", registration.deviceName)
        assertFalse(registration.simulator)
        assertEquals(listOf("phone_headset_status"), registration.tools.map { it.name })

        bridge.setMasterEnabled(false)
        assertTrue(bridge.enabledSpecs().isEmpty())

        // Every one of the eight tools can be turned on by itself once the master switch is on.
        for (tool in HeadsetPhoneTool.entries) {
            val single = HeadsetPhoneToolsBridge(registry, FakeTransport())
            single.setMasterEnabled(true)
            single.setToolEnabled(tool, true)
            assertEquals(listOf(tool.wireName), single.enabledSpecs().map { it.name })
        }
    }

    @Test
    fun disabledOrUnknownToolCallIsRefusedWithoutTouchingDevice() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = HeadsetPhoneToolsBridge(registry, transport)

        val disabled = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_volume_set", buildJsonObject { put("percent", 30) }),
        )
        assertTrue(disabled.isError)
        assertTrue(disabled.textValue().contains("switched off"))
        assertTrue(backend.setVolumes.isEmpty())
        assertEquals("c1", transport.results.single().first)
        assertEquals(disabled, transport.results.single().second)

        bridge.setMasterEnabled(true)
        bridge.setToolEnabled(HeadsetPhoneTool.Status, true)
        val stillOff = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_volume_set", buildJsonObject { put("percent", 30) }),
        )
        assertTrue(stillOff.isError)
        assertTrue(backend.setVolumes.isEmpty())

        val unknown = bridge.handleCall(PhoneToolCall("c3", "phone_device_info", JsonObject(emptyMap())))
        assertTrue(unknown.isError)
        assertTrue(unknown.textValue().contains("Unknown headset tool"))
        assertEquals(3, transport.results.size)
    }

    @Test
    fun volumeSetReadsBackRealValueAndNeverClaimsDoneWithoutReadback() = runTest {
        val backend = FakeHeadsetBackend()
        backend.mediaVolume = 40
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val verified = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_volume_set", buildJsonObject { put("percent", 30) }),
        )
        assertFalse(verified.isError)
        assertEquals("Volume set to 30%.", verified.textValue())
        assertEquals(listOf(30), backend.setVolumes)

        backend.volumeReadbackFailure = true
        val unverified = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_volume_set", buildJsonObject { put("percent", 55) }),
        )
        assertFalse(unverified.isError)
        val requestedText = unverified.textValue()
        assertTrue(requestedText.startsWith("Requested volume 55%"))
        assertTrue(requestedText.contains("could not read back"))
        assertFalse(requestedText.contains("Volume set to"))

        backend.volumeReadbackFailure = false
        backend.volumeReadbackOffset = -10
        val mismatch = bridge.handleCall(
            PhoneToolCall("c3", "phone_headset_volume_set", buildJsonObject { put("percent", 50) }),
        )
        assertFalse(mismatch.isError)
        assertEquals("Requested volume 50%; current level reads 40%.", mismatch.textValue())
        assertEquals(3, transport.results.size)

        // Out-of-range numbers are clamped as the phone tools do; wrong types are rejected.
        backend.volumeReadbackOffset = 0
        bridge.handleCall(PhoneToolCall("c4", "phone_headset_volume_set", buildJsonObject { put("percent", 150) }))
        assertEquals(100, backend.setVolumes.last())
        val invalid = bridge.handleCall(
            PhoneToolCall("c5", "phone_headset_volume_set", buildJsonObject { put("percent", "thirty") }),
        )
        assertTrue(invalid.isError)
        assertTrue(invalid.textValue().contains("Invalid argument"))
    }

    @Test
    fun brightnessSetReadsBackAndReportsMismatchOrUnavailable() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val verified = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_brightness_set", buildJsonObject { put("percent", 70) }),
        )
        assertFalse(verified.isError)
        assertEquals("Brightness set to 70%.", verified.textValue())
        assertEquals(listOf(70), backend.setBrightnesses)

        backend.brightnessReadbackFailure = true
        val unverified = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_brightness_set", buildJsonObject { put("percent", 25) }),
        )
        assertFalse(unverified.isError)
        assertTrue(unverified.textValue().startsWith("Requested brightness 25%"))
        assertFalse(unverified.textValue().contains("Brightness set to"))

        val missing = bridge.handleCall(PhoneToolCall("c3", "phone_headset_brightness_set", JsonObject(emptyMap())))
        assertTrue(missing.isError)
        assertTrue(missing.textValue().contains("Invalid argument"))
    }

    @Test
    fun appOpenReportsReadBackForegroundAppAndRefusesInvalidAlias() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val unverified = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_app_open", buildJsonObject { put("app", "feishu") }),
        )
        assertFalse(unverified.isError)
        assertTrue(unverified.textValue().startsWith("Requested opening Feishu"))
        assertTrue(backend.calls.contains("launchApp:feishu"))

        backend.foregroundApp = HeadsetAppTarget.Feishu
        val verified = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_app_open", buildJsonObject { put("app", "飞书") }),
        )
        assertFalse(verified.isError)
        assertEquals("Opened Feishu.", verified.textValue())

        val invalid = bridge.handleCall(
            PhoneToolCall("c3", "phone_headset_app_open", buildJsonObject { put("app", "employee-chat") }),
        )
        assertTrue(invalid.isError)
        assertTrue(invalid.textValue().contains("Invalid argument"))
    }

    @Test
    fun mediaControlReportsReadBackStateAndSupportsStatus() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val mismatch = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_media_control", buildJsonObject { put("action", "play") }),
        )
        assertFalse(mismatch.isError)
        assertEquals("Requested play; player state reads paused.", mismatch.textValue())
        assertEquals(listOf("media:play"), backend.calls)

        backend.playbackState = "playing"
        val play = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_media_control", buildJsonObject { put("action", "play") }),
        )
        assertEquals("Playback is playing.", play.textValue())

        backend.playbackState = null
        val unavailable = bridge.handleCall(
            PhoneToolCall("c3", "phone_headset_media_control", buildJsonObject { put("action", "pause") }),
        )
        assertFalse(unavailable.isError)
        assertTrue(unavailable.textValue().startsWith("Requested pause"))
        assertTrue(unavailable.textValue().contains("could not read back"))

        backend.playbackState = "playing"
        val status = bridge.handleCall(
            PhoneToolCall("c4", "phone_headset_media_control", buildJsonObject { put("action", "status") }),
        )
        assertFalse(status.isError)
        assertEquals("Player state is playing.", status.textValue())
        assertEquals(listOf("media:play", "media:play", "media:pause"), backend.calls)

        val invalid = bridge.handleCall(
            PhoneToolCall("c5", "phone_headset_media_control", buildJsonObject { put("action", "rewind") }),
        )
        assertTrue(invalid.isError)
        assertTrue(invalid.textValue().contains("Invalid argument"))
    }

    @Test
    fun timerStartVerifiesActiveTimerAndScreenshotReturnsLatestOrError() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val timer = bridge.handleCall(
            PhoneToolCall(
                "c1",
                "phone_headset_timer_start",
                buildJsonObject {
                    put("duration_seconds", 1_200)
                    put("label", "tea")
                },
            ),
        )
        assertFalse(timer.isError)
        assertTrue(timer.textValue().contains("Timer started for 1200 seconds"))
        assertTrue(timer.textValue().contains("timer-1"))
        assertEquals("timer:1200:tea", backend.calls.last())

        backend.activeTimerEndsAtMs = null
        val unverifiedTimer = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_timer_start", buildJsonObject { put("duration_seconds", 60) }),
        )
        assertFalse(unverifiedTimer.isError)
        assertTrue(unverifiedTimer.textValue().startsWith("Timer start requested "))
        assertTrue(unverifiedTimer.textValue().contains("could not verify"))

        backend.timerId = null
        val timerError = bridge.handleCall(
            PhoneToolCall("c3", "phone_headset_timer_start", buildJsonObject { put("duration_seconds", 60) }),
        )
        assertTrue(timerError.isError)
        assertEquals("Could not start the timer.", timerError.textValue())

        val missingDuration = bridge.handleCall(
            PhoneToolCall("c4", "phone_headset_timer_start", JsonObject(emptyMap())),
        )
        assertTrue(missingDuration.isError)
        assertTrue(missingDuration.textValue().contains("Invalid argument"))
        val badLabel = bridge.handleCall(
            PhoneToolCall(
                "c5",
                "phone_headset_timer_start",
                buildJsonObject {
                    put("duration_seconds", 60)
                    put("label", 7)
                },
            ),
        )
        assertTrue(badLabel.isError)
        assertTrue(badLabel.textValue().contains("Invalid argument"))

        val shot = bridge.handleCall(PhoneToolCall("c6", "phone_headset_screenshot_latest", JsonObject(emptyMap())))
        assertFalse(shot.isError)
        assertTrue(shot.textValue().startsWith("Latest screenshot found: shot-7"))
        assertTrue(shot.textValue().contains("/sdcard/Pictures/latest.png"))

        backend.latestScreenshot = null
        val noShot = bridge.handleCall(PhoneToolCall("c7", "phone_headset_screenshot_latest", JsonObject(emptyMap())))
        assertTrue(noShot.isError)
        assertEquals("No recent screenshot was found.", noShot.textValue())
        assertEquals(7, transport.results.size)
    }

    @Test
    fun settingsOpenReportsReadBackSectionAndStatusDescribesSnapshot() = runTest {
        val backend = FakeHeadsetBackend()
        val registry = HeadsetLocalActionRegistry(backend)
        val transport = FakeTransport()
        val bridge = bridgeWithAllTools(registry, transport)

        val opened = bridge.handleCall(
            PhoneToolCall("c1", "phone_headset_settings_open", buildJsonObject { put("section", "wifi") }),
        )
        assertFalse(opened.isError)
        assertEquals("Opened Wi-Fi settings.", opened.textValue())
        assertEquals("settings:wifi", backend.calls.last())

        backend.echoSettings = false
        val unverified = bridge.handleCall(
            PhoneToolCall("c2", "phone_headset_settings_open", buildJsonObject { put("section", "bluetooth") }),
        )
        assertFalse(unverified.isError)
        assertTrue(unverified.textValue().startsWith("Requested Bluetooth settings"))
        assertTrue(unverified.textValue().contains("could not verify"))

        val invalid = bridge.handleCall(
            PhoneToolCall("c3", "phone_headset_settings_open", buildJsonObject { put("section", "camera") }),
        )
        assertTrue(invalid.isError)
        assertTrue(invalid.textValue().contains("Invalid argument"))

        val status = bridge.handleCall(PhoneToolCall("c4", "phone_headset_status", JsonObject(emptyMap())))
        assertFalse(status.isError)
        assertEquals(
            "Headset status: battery 82%, charging, media volume 40%, brightness 60%, network wifi.",
            status.textValue(),
        )
        assertEquals(4, transport.results.size)
    }

    @Test
    fun localCommandsExecuteThroughRegistryWithReadBackSemantics() = runTest {
        val backend = FakeHeadsetBackend()
        backend.mediaVolume = 40
        val registry = HeadsetLocalActionRegistry(backend)

        val battery: HeadsetActionResult = registry.executeLocal(HeadsetLocalCommand.QueryBattery)
        assertTrue(battery.verified)
        assertEquals("Battery is 82%, charging.", battery.speech)

        val network = registry.executeLocal(HeadsetLocalCommand.QueryNetwork)
        assertTrue(network.verified)
        assertEquals("Network is wifi.", network.speech)

        val app = registry.executeLocal(HeadsetLocalCommand.OpenApp(HeadsetAppTarget.Feishu))
        assertFalse(app.verified)
        assertTrue(app.speech.startsWith("Requested opening Feishu"))
        backend.foregroundApp = HeadsetAppTarget.Feishu
        val opened = registry.executeLocal(HeadsetLocalCommand.OpenApp(HeadsetAppTarget.Feishu))
        assertTrue(opened.verified)
        assertEquals("Opened Feishu.", opened.speech)

        val streaming = registry.executeLocal(HeadsetLocalCommand.SwitchStreaming)
        assertFalse(streaming.verified)
        assertTrue(streaming.speech.startsWith("Requested switching to streaming"))
        backend.streamingActive = true
        val switched = registry.executeLocal(HeadsetLocalCommand.SwitchStreaming)
        assertTrue(switched.verified)
        assertEquals("Switched to streaming.", switched.speech)

        val play = registry.executeLocal(HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Play))
        assertFalse(play.verified)
        assertTrue(play.speech.startsWith("Requested play"))
        backend.playbackState = "playing"
        val played = registry.executeLocal(HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Play))
        assertTrue(played.verified)
        assertEquals("Playback is playing.", played.speech)
        val mediaStatus = registry.executeLocal(HeadsetLocalCommand.MediaControl(HeadsetMediaAction.Status))
        assertTrue(mediaStatus.verified)
        assertEquals("Player state is playing.", mediaStatus.speech)

        backend.mediaVolume = 40
        val adjusted = registry.executeLocal(HeadsetLocalCommand.AdjustVolume(10))
        assertTrue(adjusted.verified)
        assertEquals("Volume set to 50%.", adjusted.speech)
        assertEquals(50, backend.mediaVolume)

        backend.volumeReadbackFailure = true
        val failed = registry.executeLocal(HeadsetLocalCommand.AdjustVolume(10))
        assertTrue(failed.isError)
        assertEquals("Could not read the current volume; no change was made.", failed.speech)

        backend.status = backend.status.copy(batteryPercent = null)
        val noBattery = registry.executeLocal(HeadsetLocalCommand.QueryBattery)
        assertTrue(noBattery.isError)
        assertEquals("Could not read the headset battery level.", noBattery.speech)
    }
}
