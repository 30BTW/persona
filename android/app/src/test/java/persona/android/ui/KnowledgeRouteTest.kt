package persona.android.ui

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.Health
import persona.core.contracts.HubScope
import persona.core.contracts.api.*
import persona.core.contracts.generated.*
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HubRoute

class KnowledgeRouteTest {
    private val lan = HubRoute(Endpoint("https://hub.example.com:8443", "lan"), Health(ok = true))
    private val public = HubRoute(Endpoint("https://hub.example.net", "name"), Health(ok = true))

    @Test fun aReconnectKeepsTheLastRepositoryAndANewRouteBuildsAnother() = runTest(UnconfinedTestDispatcher()) {
        val route = MutableStateFlow<HubRoute?>(lan)
        val built = mutableListOf<String>()
        val job = launch { route.followingLastRoute { "repo:${it.endpoint.url}" }.toList(built) }
        route.value = null
        assertEquals(listOf("repo:https://hub.example.com:8443"), built)
        route.value = public
        assertEquals(listOf("repo:https://hub.example.com:8443", "repo:https://hub.example.net"), built)
        job.cancel()
    }

    @Test fun withoutARouteTheKeptRepositorySendsNothingAndFailsAsUnreachable() = runTest {
        val calls = mutableListOf<String>()
        val inner = object : KnowledgeRepository {
            override val scope = HubScope("hub1", "gen1")
            override suspend fun list(kind: KnowledgeKind, tag: String?): KnowledgeList { calls += "list"; return KnowledgeList() }
            override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = error("unused")
            override suspend fun search(query: String): List<KnowledgeHit> { calls += "search"; return emptyList() }
            override suspend fun handOff(id: String, request: MeetingHandoffRequest): MeetingHandoff {
                calls += "handOff ${request.machineId}"
                return MeetingHandoff("h1", "2026-11-19T12:00:00Z", request.machineId, request.sessionId, state = "sent")
            }
        }
        var route = false
        val kept = OnlyWithRoute(inner) { route }
        assertEquals(inner.scope, kept.scope)
        val failure = runCatching { kept.list(KnowledgeKind.entries.first()) }.exceptionOrNull()
        assertEquals(HubError.NoNetwork, (failure as HubFailure).kind)
        assertTrue(runCatching { kept.search("x") }.isFailure)
        assertEquals(emptyList<String>(), calls)
        route = true
        kept.list(KnowledgeKind.entries.first())
        val request = MeetingHandoffRequest("mac", "site", "Website redesign", "", false)
        route = false
        assertTrue(runCatching { kept.handOff("r1", request) }.isFailure)
        route = true
        kept.handOff("r1", request)
        assertEquals(listOf("list", "handOff mac"), calls)
    }

    @Test fun onlyWithRouteForwardsTopicsCurationAndFailsWithNoNetworkWhenOffline() = runTest {
        val calls = mutableListOf<String>()
        var curation = true
        val inner = object : KnowledgeRepository {
            override val scope = HubScope("hub1", "gen1")
            override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
            override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = error("unused")
            override suspend fun search(query: String): List<KnowledgeHit> = emptyList()
            override suspend fun topicsCurationEnabled(): Boolean {
                calls += "get"
                return curation
            }
            override suspend fun setTopicsCurationEnabled(enabled: Boolean): Boolean {
                calls += "set:$enabled"
                curation = enabled
                return enabled
            }
        }
        var route = false
        val kept = OnlyWithRoute(inner) { route }

        val getErr = runCatching { kept.topicsCurationEnabled() }.exceptionOrNull()
        assertTrue(getErr is HubFailure)
        assertEquals(HubError.NoNetwork, (getErr as HubFailure).kind)
        val setErr = runCatching { kept.setTopicsCurationEnabled(false) }.exceptionOrNull()
        assertTrue(setErr is HubFailure)
        assertEquals(HubError.NoNetwork, (setErr as HubFailure).kind)
        assertEquals(emptyList<String>(), calls)

        route = true
        assertTrue(kept.topicsCurationEnabled())
        assertFalse(kept.setTopicsCurationEnabled(false))
        assertFalse(kept.topicsCurationEnabled())
        assertTrue(kept.setTopicsCurationEnabled(true))
        assertEquals(listOf("get", "set:false", "get", "set:true"), calls)
    }

    @Test fun onlyWithRouteForwardsMeetingAttendanceAndFailsWithNoNetworkWhenOffline() = runTest {
        val calls = mutableListOf<String>()
        val inner = object : KnowledgeRepository {
            override val scope = HubScope("hub1", "gen1")
            override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
            override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = error("unused")
            override suspend fun search(query: String): List<KnowledgeHit> = emptyList()
            override suspend fun liveMeetingRoom(id: String): MeetingLiveRoomState {
                calls += "live:$id"
                return MeetingLiveRoomState(attendance = "listener", canSpeak = true)
            }
            override suspend fun setMeetingAttendance(id: String, role: MeetingAttendanceRole): MeetingLiveRoomState {
                calls += "set:$id:${role.wire}"
                return MeetingLiveRoomState(attendance = role.wire, canSpeak = true)
            }
        }
        var route = false
        val kept = OnlyWithRoute(inner) { route }

        val liveErr = runCatching { kept.liveMeetingRoom("r1") }.exceptionOrNull() as HubFailure
        assertEquals(HubError.NoNetwork, liveErr.kind)
        val setErr = runCatching { kept.setMeetingAttendance("r1", MeetingAttendanceRole.Participant) }.exceptionOrNull() as HubFailure
        assertEquals(HubError.NoNetwork, setErr.kind)
        assertEquals(emptyList<String>(), calls)

        route = true
        val live = kept.liveMeetingRoom("r1")
        assertEquals(MeetingAttendanceRole.Listener, live.role)
        assertEquals(true, live.canSpeak)
        val updated = kept.setMeetingAttendance("r1", MeetingAttendanceRole.Participant)
        assertEquals(MeetingAttendanceRole.Participant, updated.role)
        assertEquals(listOf("live:r1", "set:r1:participant"), calls)
    }

    @Test fun onlyWithRouteForwardsLarkMeetingJoinStopAndRecordingsNowAndFailsWithNoNetworkWhenOffline() = runTest {
        val calls = mutableListOf<String>()
        val inner = object : KnowledgeRepository {
            override val scope = HubScope("hub1", "gen1")
            override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
            override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = error("unused")
            override suspend fun search(query: String): List<KnowledgeHit> = emptyList()
            override suspend fun stopRecording(id: String): RecordingStopResponse {
                calls += "stop:$id"
                return RecordingStopResponse(RecordingStopState.Ended)
            }
            override suspend fun recordingsNow(): RecordingsNowResponse {
                calls += "now"
                return RecordingsNowResponse(
                    now = listOf(RecordingNowWire(id = "rec-bot", name = "Sync", device = RecordingDevice.Lark)),
                )
            }
            override suspend fun larkUpcomingMeetings(): LarkUpcomingMeetings {
                calls += "upcoming"
                return LarkUpcomingMeetings(calendar = LarkCalendarAccess.Ready, events = emptyList())
            }
            override suspend fun larkCalendarGrant(): LarkCalendarGrant {
                calls += "grant"
                return LarkCalendarGrant(link = "https://accounts.example.com/verify")
            }
            override suspend fun joinLarkMeeting(request: LarkMeetingJoinRequest): LarkMeetingJoin {
                calls += "join:${request.meetingNo}"
                return LarkMeetingJoin(
                    recordingId = LarkJoinRecordingID("rec-wait"),
                    state = LarkMeetingJoinState.Waiting,
                )
            }
            override suspend fun larkMeetingJoinStatus(recordingId: LarkJoinRecordingID): LarkMeetingJoin {
                calls += "status:${recordingId.raw}"
                return LarkMeetingJoin(
                    recordingId = recordingId,
                    state = LarkMeetingJoinState.Joined,
                )
            }
            override suspend fun configureFeishuMeetingPermissions(): FeishuMeetingConfigureResponse {
                calls += "configure"
                return FeishuMeetingConfigureResponse(ok = true)
            }
        }
        var route = false
        val kept = OnlyWithRoute(inner) { route }
        val joinReq = LarkMeetingJoinRequest(meetingNo = "123456789")
        val recId = LarkJoinRecordingID("rec-wait")

        assertEquals(HubError.NoNetwork, (runCatching { kept.stopRecording("rec-wait") }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.recordingsNow() }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.larkUpcomingMeetings() }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.larkCalendarGrant() }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.joinLarkMeeting(joinReq) }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.larkMeetingJoinStatus(recId) }.exceptionOrNull() as HubFailure).kind)
        assertEquals(HubError.NoNetwork, (runCatching { kept.configureFeishuMeetingPermissions() }.exceptionOrNull() as HubFailure).kind)
        assertEquals(emptyList<String>(), calls)

        route = true
        assertEquals(RecordingStopState.Ended, kept.stopRecording("rec-wait").state)
        assertEquals(RecordingDevice.Lark, kept.recordingsNow().now.single().device)
        assertEquals(LarkCalendarAccess.Ready, kept.larkUpcomingMeetings().calendar)
        assertEquals("https://accounts.example.com/verify", kept.larkCalendarGrant().link)
        assertEquals(LarkMeetingJoinState.Waiting, kept.joinLarkMeeting(joinReq).state)
        assertEquals(LarkMeetingJoinState.Joined, kept.larkMeetingJoinStatus(recId).state)
        assertTrue(kept.configureFeishuMeetingPermissions().ok)
        assertEquals(
            listOf("stop:rec-wait", "now", "upcoming", "grant", "join:123456789", "status:rec-wait", "configure"),
            calls,
        )
    }
}
