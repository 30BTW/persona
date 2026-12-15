package persona.module.knowledge.recording

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.api.FeishuMeetingConfigureResponse
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.RecordingDevice
import persona.core.contracts.api.RecordingNowWire
import persona.core.contracts.api.RecordingStopResponse
import persona.core.contracts.api.RecordingStopState
import persona.core.contracts.api.RecordingsNowResponse
import persona.core.contracts.generated.LarkCalendarAccess
import persona.core.contracts.generated.LarkCalendarEventID
import persona.core.contracts.generated.LarkCalendarGrant
import persona.core.contracts.generated.LarkJoinRecordingID
import persona.core.contracts.generated.LarkMeetingJoin
import persona.core.contracts.generated.LarkMeetingJoinAction
import persona.core.contracts.generated.LarkMeetingJoinReason
import persona.core.contracts.generated.LarkMeetingJoinRequest
import persona.core.contracts.generated.LarkMeetingJoinState
import persona.core.contracts.generated.LarkUpcomingMeeting
import persona.core.contracts.generated.LarkUpcomingMeetings
import java.io.IOException

@OptIn(ExperimentalCoroutinesApi::class)
class LarkMeetingJoinViewModelTest {

    private val testDispatcher = StandardTestDispatcher()

    @Before fun setUp() {
        Dispatchers.setMain(testDispatcher)
    }

    @After fun tearDown() {
        Dispatchers.resetMain()
    }

    @Test fun meetingNumberHelpersMatchProtocolRules() {
        assertEquals("123456789", meetingDigits("123456789"))
        assertEquals("123456789", meetingDigits("123 456 789"))
        assertEquals("123456789", meetingDigits(" 123-456-789 "))
        assertEquals("123456789", meetingDigits("https://vc.feishu.cn/j/123456789"))
        assertEquals("987654321", meetingDigits("https://vc.larksuite.com/j/987654321?from=cal"))
        assertNull(meetingDigits(""))
        assertNull(meetingDigits("12345678"))
        assertNull(meetingDigits("1234567890"))
        assertNull(meetingDigits("12345678a"))
        assertNull(meetingDigits("https://vc.feishu.cn/j/1234567890"))

        assertEquals("123 456 789", groupMeetingDigits("123456789"))
        assertEquals("123 4", formatMeetingNumberInput("1234"))
        assertEquals("123 456 789", formatMeetingNumberInput("123-456-789"))
        assertEquals("123 456 789", formatMeetingNumberInput("https://vc.feishu.cn/j/123456789"))
        assertEquals("123 456 789", formatMeetingNumberInput("Meeting ID: 123 456 789"))
        assertEquals("123 456 789 or 987 654 321", formatMeetingNumberInput("123 456 789 or 987 654 321"))
        assertEquals("weekly sync", formatMeetingNumberInput("weekly sync"))

        assertEquals("https://accounts.example.com/auth", safeExternalWebUrl(" https://accounts.example.com/auth "))
        assertNull(safeExternalWebUrl("javascript:alert(1)"))
        assertNull(safeExternalWebUrl("https://user:pass@accounts.example.com/auth"))
    }

    @Test fun resolveJoinFailureActionObeysExplicitActionAndFallsBackWhenOmitted() {
        // Explicit action=none wins over reason=password_required
        assertEquals(
            LarkMeetingJoinAction.None,
            resolveJoinFailureAction(LarkMeetingJoinAction.None, LarkMeetingJoinReason.PasswordRequired),
        )
        assertEquals(
            LarkMeetingJoinAction.Password,
            resolveJoinFailureAction(LarkMeetingJoinAction.Password, LarkMeetingJoinReason.PasswordRequired),
        )
        assertEquals(
            LarkMeetingJoinAction.EnablePermissions,
            resolveJoinFailureAction(LarkMeetingJoinAction.EnablePermissions, LarkMeetingJoinReason.NoPermission),
        )
        // Unknown action reads as none
        assertEquals(
            LarkMeetingJoinAction.None,
            resolveJoinFailureAction(LarkMeetingJoinAction.Unknown("dance"), LarkMeetingJoinReason.NoPermission),
        )
        // Omitted action falls back to reason
        assertEquals(
            LarkMeetingJoinAction.Password,
            resolveJoinFailureAction(null, LarkMeetingJoinReason.PasswordWrong),
        )
        assertEquals(
            LarkMeetingJoinAction.EnablePermissions,
            resolveJoinFailureAction(null, LarkMeetingJoinReason.NoPermission),
        )
    }

    @Test fun withoutFeatureEnabledNoLarkCallsAreMade() = runTest(testDispatcher) {
        val repo = FakeLarkRepository()
        val vm = LarkMeetingJoinViewModel(FakeConnection(repo))
        try {
            vm.setFeatureEnabled(false)
            vm.setMeetingsTabVisible(true)
            runCurrent()

            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()

            assertEquals(MeetingSourceChoice.ThisDevice, vm.state.value.sourceChoice)
            assertEquals(0, repo.upcomingCalls)
            assertEquals(0, repo.joinCalls.size)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun calendarSelectionGrantFlowAndPollingUntilReady() = runTest(testDispatcher) {
        var nowMs = 1_000L
        val repo = FakeLarkRepository().apply {
            upcomingAnswers += {
                LarkUpcomingMeetings(calendar = LarkCalendarAccess.NeedsGrant, events = emptyList())
            }
            upcomingAnswers += {
                LarkUpcomingMeetings(
                    calendar = LarkCalendarAccess.NeedsGrant,
                    events = emptyList(),
                    grantPending = true,
                    grantLink = "https://accounts.example.com/verify",
                )
            }
            upcomingAnswers += {
                LarkUpcomingMeetings(calendar = LarkCalendarAccess.Ready, events = listOf(SAMPLE_EVENT))
            }
            grantAnswer = { LarkCalendarGrant(link = "https://accounts.example.com/verify") }
        }
        val vm = LarkMeetingJoinViewModel(
            FakeConnection(repo),
            nowMillis = { nowMs },
            grantPollMillis = 5_000L,
            elsewherePollMillis = 60_000L,
        )
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsTabVisible(true)
            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()

            val needsGrant = vm.state.value.calendar as LarkCalendarState.NeedsGrant
            assertFalse(needsGrant.grantPending)

            val openedLinks = mutableListOf<String>()
            vm.requestCalendarGrant { openedLinks += it }
            runCurrent()
            assertEquals(1, repo.grantCalls)
            assertEquals(listOf("https://accounts.example.com/verify"), openedLinks)
            val pending = vm.state.value.calendar as LarkCalendarState.NeedsGrant
            assertTrue(pending.grantPending)

            // Calling again while pending reopens the same link without another POST calendar-grant
            vm.requestCalendarGrant { openedLinks += it }
            runCurrent()
            assertEquals(1, repo.grantCalls)
            assertEquals(2, openedLinks.size)

            // Advance 5s -> still needs_grant
            nowMs += 5_000L
            advanceTimeBy(5_000L)
            runCurrent()
            assertTrue(vm.state.value.calendar is LarkCalendarState.NeedsGrant)

            // Advance another 5s -> becomes Ready with event!
            nowMs += 5_000L
            advanceTimeBy(5_000L)
            runCurrent()
            val ready = vm.state.value.calendar as LarkCalendarState.Ready
            assertEquals(1, ready.events.size)

            // Selecting event clears manual number; typing number clears event
            vm.selectEvent(SAMPLE_EVENT)
            assertEquals(SAMPLE_EVENT.eventId, vm.state.value.pick.event?.eventId)
            assertTrue(vm.state.value.pick.isReady)
            vm.updateNumber("987654321")
            assertNull(vm.state.value.pick.event)
            assertEquals("987 654 321", vm.state.value.pick.number)
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun waitingPollEvery15sJoinedAutoOpensAndCancelStopsWait() = runTest(testDispatcher) {
        val repo = FakeLarkRepository().apply {
            upcomingAnswers += { LarkUpcomingMeetings(LarkCalendarAccess.Ready, listOf(SAMPLE_EVENT)) }
            joinAnswer = {
                LarkMeetingJoin(
                    recordingId = LarkJoinRecordingID("rec-wait-1"),
                    state = LarkMeetingJoinState.Waiting,
                    reason = LarkMeetingJoinReason.NotStarted,
                    message = "The meeting hasn't started.",
                    giveUpAt = "2026-12-15T10:00:00Z",
                )
            }
            pollAnswers += {
                LarkMeetingJoin(
                    recordingId = LarkJoinRecordingID("rec-wait-1"),
                    state = LarkMeetingJoinState.Waiting,
                    reason = LarkMeetingJoinReason.NotStarted,
                )
            }
            pollAnswers += {
                LarkMeetingJoin(
                    recordingId = LarkJoinRecordingID("rec-wait-1"),
                    state = LarkMeetingJoinState.Joined,
                )
            }
        }
        val vm = LarkMeetingJoinViewModel(
            FakeConnection(repo),
            waitingPollMillis = 15_000L,
            elsewherePollMillis = 60_000L,
        )
        val opened = mutableListOf<String>()
        val collectJob = launch { vm.openRecordingEvents.collect { opened += it } }
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsTabVisible(true)
            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()

            vm.selectEvent(SAMPLE_EVENT)
            vm.updatePassword("secret123")
            vm.submitJoin()
            runCurrent()

            // Password was sent on the wire, but is NOT retained in picker or join state
            assertEquals("secret123", repo.joinCalls.single().password)
            assertEquals("", vm.state.value.pick.password)
            assertNull(vm.state.value.join?.request?.password)
            assertEquals(LarkJoinPhase.Waiting, vm.state.value.join?.phase)
            assertEquals(0, repo.pollCalls.size)

            // After 15s -> poll #1 (still waiting)
            advanceTimeBy(15_000L)
            runCurrent()
            assertEquals(1, repo.pollCalls.size)
            assertEquals(LarkJoinPhase.Waiting, vm.state.value.join?.phase)

            // After another 15s -> poll #2 (joined -> opens recording immediately!)
            advanceTimeBy(15_000L)
            runCurrent()
            assertEquals(2, repo.pollCalls.size)
            assertEquals(LarkJoinPhase.Joined, vm.state.value.join?.phase)
            assertEquals(listOf("rec-wait-1"), opened)

            // Test cancelling a waiting join via POST /api/v1/recordings/{id}/stop
            vm.leaveJoin()
            vm.updateNumber("https://vc.feishu.cn/j/987654321")
            vm.submitJoin()
            runCurrent()
            assertEquals(LarkJoinPhase.Waiting, vm.state.value.join?.phase)
            vm.cancelWaiting()
            runCurrent()
            assertEquals(listOf("rec-wait-1"), repo.stopCalls)
            assertNull(vm.state.value.join)
        } finally {
            collectJob.cancel()
            vm.closeForTest()
        }
    }

    @Test fun failedPasswordRetryPermissionsConfigureRefusalsAndFallback() = runTest(testDispatcher) {
        val repo = FakeLarkRepository().apply {
            upcomingAnswers += { LarkUpcomingMeetings(LarkCalendarAccess.Unavailable, emptyList()) }
            joinAnswer = {
                LarkMeetingJoin(
                    state = LarkMeetingJoinState.Failed,
                    reason = LarkMeetingJoinReason.PasswordRequired,
                    message = "This meeting needs a password.",
                    retryable = true,
                    action = LarkMeetingJoinAction.Password,
                )
            }
        }
        val vm = LarkMeetingJoinViewModel(FakeConnection(repo), elsewherePollMillis = 60_000L)
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsTabVisible(true)
            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()

            vm.updateNumber("123456789")
            vm.submitJoin()
            runCurrent()

            val pwdFailed = vm.state.value.join!!
            assertEquals(LarkJoinPhase.Failed, pwdFailed.phase)
            assertEquals("This meeting needs a password.", pwdFailed.message)
            assertEquals(LarkMeetingJoinAction.Password, pwdFailed.action)
            assertTrue(pwdFailed.retryable)

            // Retry with password -> no_permission
            repo.joinAnswer = {
                LarkMeetingJoin(
                    state = LarkMeetingJoinState.Failed,
                    reason = LarkMeetingJoinReason.NoPermission,
                    message = "The Feishu bot lacks meeting permission.",
                    retryable = true,
                    action = LarkMeetingJoinAction.EnablePermissions,
                )
            }
            vm.retryJoin("2468")
            runCurrent()
            assertEquals("2468", repo.joinCalls.last().password)
            assertNull(vm.state.value.join?.request?.password)
            assertEquals(LarkMeetingJoinAction.EnablePermissions, vm.state.value.join?.action)

            // Enable permissions returns apply_url
            repo.configureAnswer = {
                FeishuMeetingConfigureResponse(
                    ok = false,
                    reason = "Approve meeting scopes in Feishu.",
                    applyUrl = "https://open.example.com/apply?scopes=vc",
                )
            }
            vm.enableMeetingPermissions()
            runCurrent()
            val outcome = vm.state.value.join?.permissionsOutcome
            assertNotNull(outcome)
            assertFalse(outcome!!.ok)
            assertTrue(outcome.isApplyLink)
            assertEquals("https://open.example.com/apply?scopes=vc", outcome.link)

            // Fallback to this device switches source back to ThisDevice and clears join card
            vm.fallbackToThisDevice()
            assertNull(vm.state.value.join)
            assertEquals(MeetingSourceChoice.ThisDevice, vm.state.value.sourceChoice)

            // 400 invalid_meeting_no sets field error without keeping join card
            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            repo.joinAnswer = {
                throw FakeHubCodedException(400, "invalid_meeting_no", """{"error":"Bad number from hub","code":"invalid_meeting_no"}""")
            }
            vm.updateNumber("123456789")
            vm.submitJoin()
            runCurrent()
            assertNull(vm.state.value.join)
            assertTrue(vm.state.value.pick.numberRefused)
            assertEquals("Bad number from hub", vm.state.value.pick.numberErrorMessage)

            // 409 lark_meeting_join_off hides the Feishu meeting option
            repo.joinAnswer = {
                throw FakeHubCodedException(409, "lark_meeting_join_off", """{"error":"Join is off","code":"lark_meeting_join_off"}""")
            }
            vm.submitJoin()
            runCurrent()
            assertTrue(vm.state.value.hiddenByHub)
            assertEquals(LarkJoinPhase.Failed, vm.state.value.join?.phase)
            assertEquals("Join is off", vm.state.value.join?.message)
            vm.leaveJoin()
            assertEquals(MeetingSourceChoice.ThisDevice, vm.state.value.sourceChoice)
            assertFalse(vm.state.value.isLarkAvailable(true))
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun forbidden403OnUpcomingHidesOptionAndElsewhereListsLarkBot() = runTest(testDispatcher) {
        val repo = FakeLarkRepository().apply {
            nowAnswer = {
                RecordingsNowResponse(
                    now = listOf(
                        RecordingNowWire(
                            id = "rec-bot-live",
                            name = "Sprint Planning",
                            device = RecordingDevice.Lark,
                            startedAt = "2026-12-15T08:00:00Z",
                        ),
                    ),
                )
            }
            upcomingAnswers += {
                throw FakeHubCodedException(403, "forbidden", """{"error":"Not your device","code":"forbidden"}""")
            }
        }
        val vm = LarkMeetingJoinViewModel(FakeConnection(repo), elsewherePollMillis = 60_000L)
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsTabVisible(true)
            runCurrent()

            assertEquals(1, vm.state.value.elsewhere.size)
            assertEquals(RecordingDevice.Lark, vm.state.value.elsewhere[0].device)

            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()
            assertTrue(vm.state.value.hiddenByHub)
            assertEquals(MeetingSourceChoice.ThisDevice, vm.state.value.sourceChoice)

            // Stop elsewhere recording removes it
            vm.stopElsewhere("rec-bot-live")
            repo.nowAnswer = { RecordingsNowResponse(emptyList()) }
            runCurrent()
            assertEquals(listOf("rec-bot-live"), repo.stopCalls)
            assertTrue(vm.state.value.elsewhere.isEmpty())
        } finally {
            vm.closeForTest()
        }
    }

    @Test fun lostWaitingState404ProbesRecordingDetailAndOpensIfJoined() = runTest(testDispatcher) {
        val repo = FakeLarkRepository().apply {
            upcomingAnswers += { LarkUpcomingMeetings(LarkCalendarAccess.Unavailable, emptyList()) }
            joinAnswer = {
                LarkMeetingJoin(
                    recordingId = LarkJoinRecordingID("rec-lost"),
                    state = LarkMeetingJoinState.Waiting,
                    reason = LarkMeetingJoinReason.NotStarted,
                )
            }
            pollAnswers += {
                throw FakeHubCodedException(404, "join_not_found", """{"error":"Not tracked","code":"join_not_found"}""")
            }
            detailAnswer = { _, id -> KnowledgeDetail(kind = "recordings", id = id, path = "recordings/$id") }
        }
        val vm = LarkMeetingJoinViewModel(FakeConnection(repo), waitingPollMillis = 15_000L, elsewherePollMillis = 60_000L)
        val opened = mutableListOf<String>()
        val collectJob = launch { vm.openRecordingEvents.collect { opened += it } }
        try {
            vm.setFeatureEnabled(true)
            vm.setMeetingsTabVisible(true)
            vm.selectSource(MeetingSourceChoice.FeishuMeeting)
            runCurrent()
            vm.updateNumber("123456789")
            vm.submitJoin()
            runCurrent()

            advanceTimeBy(15_000L)
            runCurrent()
            assertNull(vm.state.value.join)
            assertEquals(listOf("rec-lost"), opened)
        } finally {
            collectJob.cancel()
            vm.closeForTest()
        }
    }

    private companion object {
        val SAMPLE_EVENT = LarkUpcomingMeeting(
            eventId = LarkCalendarEventID("ev-1"),
            title = "Weekly sync",
            start = "2026-12-15T08:00:00Z",
            end = "2026-12-15T09:00:00Z",
            meetingNo = "123456789",
            isOrganizer = false,
            organizerName = "Alex Doe",
            inProgress = true,
            private = false,
        )
    }
}

private class FakeConnection(repo: KnowledgeRepository?) : KnowledgeConnection {
    override val current = MutableStateFlow(repo)
}

private class FakeHubCodedException(
    override val status: Int?,
    override val code: String?,
    override val rawBody: String?,
) : IOException("HTTP $status"), HubCodedFailure

private class FakeLarkRepository : KnowledgeRepository {
    override val scope = HubScope("hub-1", "gen-1")
    var upcomingCalls = 0
    var grantCalls = 0
    val joinCalls = mutableListOf<LarkMeetingJoinRequest>()
    val pollCalls = mutableListOf<LarkJoinRecordingID>()
    val stopCalls = mutableListOf<String>()

    val upcomingAnswers = ArrayDeque<() -> LarkUpcomingMeetings>()
    var grantAnswer: () -> LarkCalendarGrant = { LarkCalendarGrant("https://accounts.example.com/grant") }
    var joinAnswer: () -> LarkMeetingJoin = { LarkMeetingJoin(state = LarkMeetingJoinState.Joined, recordingId = LarkJoinRecordingID("rec-1")) }
    val pollAnswers = ArrayDeque<() -> LarkMeetingJoin>()
    var nowAnswer: () -> RecordingsNowResponse = { RecordingsNowResponse() }
    var configureAnswer: () -> FeishuMeetingConfigureResponse = { FeishuMeetingConfigureResponse(ok = true) }
    var detailAnswer: (KnowledgeKind, String) -> KnowledgeDetail = { _, _ -> throw IOException("404") }

    override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
    override suspend fun detail(kind: KnowledgeKind, id: String) = detailAnswer(kind, id)
    override suspend fun search(query: String): List<KnowledgeHit> = emptyList()

    override suspend fun recordingsNow(): RecordingsNowResponse = nowAnswer()

    override suspend fun larkUpcomingMeetings(): LarkUpcomingMeetings {
        upcomingCalls++
        return upcomingAnswers.removeFirstOrNull()?.invoke()
            ?: LarkUpcomingMeetings(LarkCalendarAccess.Ready, emptyList())
    }

    override suspend fun larkCalendarGrant(): LarkCalendarGrant {
        grantCalls++
        return grantAnswer()
    }

    override suspend fun joinLarkMeeting(request: LarkMeetingJoinRequest): LarkMeetingJoin {
        joinCalls += request
        return joinAnswer()
    }

    override suspend fun larkMeetingJoinStatus(recordingId: LarkJoinRecordingID): LarkMeetingJoin {
        pollCalls += recordingId
        return pollAnswers.removeFirstOrNull()?.invoke()
            ?: LarkMeetingJoin(recordingId = recordingId, state = LarkMeetingJoinState.Waiting)
    }

    override suspend fun stopRecording(id: String): RecordingStopResponse {
        stopCalls += id
        return RecordingStopResponse(RecordingStopState.Ended)
    }

    override suspend fun configureFeishuMeetingPermissions(): FeishuMeetingConfigureResponse = configureAnswer()
}
