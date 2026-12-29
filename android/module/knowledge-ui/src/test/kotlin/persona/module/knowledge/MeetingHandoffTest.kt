package persona.module.knowledge

import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.HubScope
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.KnowledgeSegment
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MeetingHandoff
import persona.core.contracts.api.MeetingHandoffRequest
import persona.core.contracts.api.MinutesItem
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.RecordingMinutes
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

/** Meeting entry, target and history rules (#10092); no Android UI is needed for these decisions. */
class MeetingHandoffTest {
    private val now = Instant.parse("2026-11-19T12:00:00Z")

    private fun agent(id: String, at: String, machine: String = "mac", extra: Session.() -> Session = { this }) =
        Session(machineId = machine, sessionId = id, title = id, status = "idle", updatedAt = at).extra()

    @Test fun targetsAreInboxHandToAILessEveryMeetingExclusionLatestFirst() {
        val sessions = listOf(
            agent("older", "2026-11-19T10:00:00Z"),
            agent("latest", "2026-11-19T11:00:00Z").copy(status = "working"), // A busy Agent still takes messages.
            agent("persona", "2026-11-19T11:30:00Z").copy(assistant = true),
            agent("offline", "2026-11-19T11:29:00Z").copy(status = "offline"),
            agent("read-only", "2026-11-19T11:28:00Z").copy(
                sourceKind = "codex_app_server", capabilities = SessionCapabilities(read = true, send = false)),
            agent("subagent", "2026-11-19T11:27:00Z").copy(isSubagent = true),
            agent("interrupted", "2026-11-19T11:26:00Z").copy(status = "interrupted"),
            agent("allow-all", "2026-11-19T11:25:00Z").copy(permissionMode = "bypassPermissions"),
            agent("away", "2026-11-19T11:24:00Z", machine = "away"),
            agent("missing-computer", "2026-11-19T11:23:00Z", machine = "missing"),
            agent("sends", "2026-11-19T09:00:00Z").copy(
                sourceKind = "codex_app_server", capabilities = SessionCapabilities(read = true, send = true)),
        )
        val machines = listOf(Machine("mac", online = true), Machine("away", online = false))

        assertEquals(listOf("latest", "older", "sends"), meetingHandoffTargets(sessions, machines).map { it.sessionId })
        assertTrue(meetingHandoffTargets(emptyList(), machines).isEmpty())
    }

    @Test fun entryRequiresAnEndedMeetingMaterialAndAnEligibleTarget() {
        val target = agent("latest", "2026-11-19T11:00:00Z")
        val targets = listOf(target)
        val ready = recording()
        assertTrue(meetingHandoffEligible(ready, targets, now))
        assertFalse(meetingHandoffEligible(ready, emptyList(), now))
        assertFalse(meetingHandoffEligible(recording(minutes = null, chars = 0), targets, now))
        assertFalse(meetingHandoffEligible(recording(endedAt = null, updated = now.toString()), targets, now))
        assertFalse(meetingHandoffEligible(recording(endedAt = null, updated = null), targets, now))
        assertFalse(meetingHandoffEligible(recording(room = "ready"), targets, now))
        assertFalse(meetingHandoffEligible(recording(room = "starting"), targets, now))
        assertFalse(meetingHandoffEligible(recording(room = "unavailable"), targets, now))
        assertTrue(meetingHandoffEligible(recording(room = "ended"), targets, now))
        assertTrue(meetingHandoffEligible(recording(endedAt = null, updated = "2026-11-18T11:59:59Z"), targets, now))
        assertFalse(meetingHandoffEligible(recording(kind = "other"), targets, now))
        assertFalse(meetingHandoffEligible(recording(allDay = true), targets, now))
    }

    @Test fun secondaryGroupUsesOnlyItsOwnQualifiedTargetsAndReceipts() {
        val primary = agent("primary", "2026-11-19T11:00:00Z")
        val secondary = agent("secondary", "2026-11-19T11:30:00Z", machine = "mac~g1234abcd")
        val sessions = listOf(primary, secondary)
        val machines = listOf(Machine("mac", online = true), Machine("mac~g1234abcd", online = true))
        assertEquals(listOf("primary"), meetingHandoffTargets(sessions, machines).map { it.sessionId })
        assertEquals(listOf("secondary"), meetingHandoffTargets(sessions, machines, "g1234abcd").map { it.sessionId })

        val meta = JsonCodec.parseToJsonElement("""{"handoffs":[
            {"id":"h1","at":"2026-11-19T12:00:00Z","machine_id":"mac","session_id":"secondary","state":"sent"}
            ]}""").jsonObject
        assertEquals("mac~g1234abcd", latestMeetingHandoff(meta, "g1234abcd")?.machineId)
    }

    @Test fun materialIsMinutesOrRetainedTranscriptNeverOnlyAnEchoOrTrimmedText() {
        assertTrue(meetingHandoffEligible(recording(minutes = null, chars = 12), listOf(agent("a", "2026-11-19T11:00:00Z")), now))
        assertTrue(meetingHandoffEligible(recording(minutes = null,
            segments = listOf(KnowledgeSegment(text = "Decision")), chars = null), listOf(agent("a", "2026-11-19T11:00:00Z")), now))
        assertFalse(meetingHandoffEligible(recording(minutes = null, chars = null,
            segments = listOf(KnowledgeSegment(text = "Persona answer", echo = true))), listOf(agent("a", "2026-11-19T11:00:00Z")), now))
        assertFalse(meetingHandoffEligible(recording(minutes = null, chars = 100, trimmed = true,
            segments = listOf(KnowledgeSegment(text = "Old transcript"))), listOf(agent("a", "2026-11-19T11:00:00Z")), now))
        // A trimmed meeting ended and keeps its minutes, but has no transcript to offer.
        val trimmed = recording(trimmed = true, endedAt = null, updated = now.toString())
        assertTrue(meetingHandoffEligible(trimmed, listOf(agent("a", "2026-11-19T11:00:00Z")), now))
        assertFalse(meetingHandoffTranscriptOffered(trimmed))
        assertTrue(meetingHandoffTranscriptOffered(recording(minutes = null, chars = 1)))
        assertFalse(meetingHandoffTranscriptOffered(recording(minutes = null, chars = 0)))
    }

    @Test fun latestReadableHandoffSkipsMalformedAndUnknownHistoryWithoutLosingOrder() {
        val meta = JsonCodec.parseToJsonElement("""{"handoffs":[
            {"id":"h1","at":"2026-11-19T10:00:00Z","machine_id":"mac","session_id":"site","title":"Website redesign","state":"sent"},
            "bad",
            {"id":"h2","at":"2026-11-19T11:00:00Z","machine_id":"mac","session_id":"board","transcript":true,"state":"failed","problem":"unavailable"},
            {"id":"missing-required-fields","state":"sent"},
            {"id":"h4","at":"2026-11-19T12:00:00Z","machine_id":"mac","session_id":"other","state":"queued"}
            ]}""").jsonObject

        val last = latestMeetingHandoff(meta)!!

        assertEquals("h2", last.id)
        assertEquals("board", last.sessionId)
        assertEquals(true, last.transcript)
        assertEquals("failed", last.state)
        assertEquals("unavailable", last.problem)
        assertNull(latestMeetingHandoff(buildJsonObject { put("handoffs", "not a list") }))
        assertNull(latestMeetingHandoff(null))
    }

    @Test fun aResultMadeOnThePageStaysUntilANewerDetailResultArrives() {
        val kept = MeetingHandoff("h1", "2026-11-19T10:00:00Z", "mac", "site", state = "sent")
        val made = MeetingHandoff("h2", "2026-11-19T11:00:00Z", "mac", "board",
            title = "Data board", transcript = true, state = "failed", problem = "send_failed")

        assertEquals(made, newerMeetingHandoff(made, kept))
        assertEquals(made, newerMeetingHandoff(made, null))
        assertEquals(kept, newerMeetingHandoff(null, kept))
        assertEquals(made, newerMeetingHandoff(kept, made))
        assertNull(newerMeetingHandoff(null, null))
    }

    @Test fun targetsExcludeOtherAssistantSessionsByDefault() {
        val sessions = listOf(
            agent("unstamped", "2026-11-19T11:30:00Z").copy(manager = null),
            agent("blank", "2026-11-19T11:20:00Z").copy(manager = ""),
            agent("whitespace", "2026-11-19T11:15:00Z").copy(manager = "   "),
            agent("default-explicit", "2026-11-19T11:10:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("other-assistant", "2026-11-19T11:40:00Z").copy(manager = "work"),
        )
        val machines = listOf(Machine("mac", online = true))

        assertEquals(
            listOf("unstamped", "blank", "whitespace", "default-explicit"),
            meetingHandoffTargets(sessions, machines).map { it.sessionId },
        )
    }

    @Test fun targetsFilterStrictlyByPageOwnerAndDefaultManagerId() {
        val sessions = listOf(
            agent("unstamped", "2026-11-19T11:50:00Z").copy(manager = null),
            agent("blank", "2026-11-19T11:45:00Z").copy(manager = ""),
            agent("builtin", "2026-11-19T11:40:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("work-latest", "2026-11-19T11:30:00Z").copy(manager = "work"),
            agent("work-older", "2026-11-19T11:10:00Z").copy(manager = "work"),
            agent("personal", "2026-11-19T11:20:00Z").copy(manager = "personal"),
        )
        val machines = listOf(Machine("mac", online = true))

        // Named non-default owner sees only its own sessions, never unstamped/default/other sessions.
        assertEquals(
            listOf("work-latest", "work-older"),
            meetingHandoffTargets(sessions, machines, owner = "work").map { it.sessionId },
        )
        // Default owner sees unstamped, blank, and explicitly stamped default sessions only.
        assertEquals(
            listOf("unstamped", "blank", "builtin"),
            meetingHandoffTargets(sessions, machines, owner = ManagerRoster.ASSISTANT_MANAGER).map { it.sessionId },
        )
        // Custom defaultManagerId maps unstamped/blank sessions to that default, not to "assistant".
        assertEquals(
            listOf("unstamped", "blank", "work-latest", "work-older"),
            meetingHandoffTargets(sessions, machines, owner = "work", defaultManagerId = "work").map { it.sessionId },
        )
        assertEquals(
            listOf("builtin"),
            meetingHandoffTargets(sessions, machines, owner = ManagerRoster.ASSISTANT_MANAGER, defaultManagerId = "work").map { it.sessionId },
        )
    }

    @Test fun targetsReturnEmptyWhenOnlyOtherAssistantsHaveEligibleAgents() {
        val sessions = listOf(
            agent("unstamped", "2026-11-19T11:50:00Z").copy(manager = null),
            agent("builtin", "2026-11-19T11:40:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("personal", "2026-11-19T11:30:00Z").copy(manager = "personal"),
        )
        val machines = listOf(Machine("mac", online = true))

        val targets = meetingHandoffTargets(sessions, machines, owner = "work")
        assertTrue(targets.isEmpty())
        assertFalse(meetingHandoffEligible(recording(), targets, now))
    }

    @Test fun legacySingleAssistantHubWithBlankDefaultIdKeepsDefaultSessions() {
        val sessions = listOf(
            agent("legacy-null", "2026-11-19T11:30:00Z").copy(manager = null),
            agent("legacy-empty", "2026-11-19T11:20:00Z").copy(manager = ""),
            agent("legacy-assistant", "2026-11-19T11:10:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
        )
        val machines = listOf(Machine("mac", online = true))

        assertEquals(
            listOf("legacy-null", "legacy-empty", "legacy-assistant"),
            meetingHandoffTargets(sessions, machines, owner = null, defaultManagerId = "").map { it.sessionId },
        )
        assertEquals(
            listOf("legacy-null", "legacy-empty", "legacy-assistant"),
            meetingHandoffTargets(sessions, machines, owner = "", defaultManagerId = "").map { it.sessionId },
        )
    }

    @Test fun rosterFallbackKeepsUnlistedRemovedAndInstallingSessionsOnDefaultOwnerOnly() {
        val roster = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
                HubManager("work", "Work", online = true),
                HubManager("installing-helper", "Installing", installing = "2026-11-19T12:10:00Z"),
            ),
            defaultId = "assistant",
        )
        val sessions = listOf(
            agent("removed", "2026-11-19T11:55:00Z").copy(manager = "removed"),
            agent("installing", "2026-11-19T11:50:00Z").copy(manager = "installing-helper"),
            agent("unknown", "2026-11-19T11:45:00Z").copy(manager = "unknown"),
            agent("unstamped", "2026-11-19T11:40:00Z").copy(manager = null),
            agent("blank", "2026-11-19T11:35:00Z").copy(manager = ""),
            agent("whitespace", "2026-11-19T11:30:00Z").copy(manager = "   "),
            agent("default-explicit", "2026-11-19T11:25:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("work-agent", "2026-11-19T11:20:00Z").copy(manager = "work"),
        )
        val machines = listOf(Machine("mac", online = true))

        val expectedDefault = listOf("removed", "installing", "unknown", "unstamped", "blank", "whitespace", "default-explicit")
        assertEquals(expectedDefault, meetingHandoffTargets(sessions, machines, owner = null, roster = roster).map { it.sessionId })
        assertEquals(expectedDefault, meetingHandoffTargets(sessions, machines, owner = "", roster = roster).map { it.sessionId })
        assertEquals(expectedDefault, meetingHandoffTargets(sessions, machines, owner = "   ", roster = roster).map { it.sessionId })
        assertEquals(expectedDefault, meetingHandoffTargets(sessions, machines, owner = ManagerRoster.ASSISTANT_MANAGER, roster = roster).map { it.sessionId })

        // Non-default listed assistant stays strictly isolated from fallback and default sessions.
        assertEquals(
            listOf("work-agent"),
            meetingHandoffTargets(sessions, machines, owner = "work", roster = roster).map { it.sessionId },
        )
        assertTrue(
            meetingHandoffTargets(
                sessions.filter { it.sessionId != "work-agent" },
                machines,
                owner = "work",
                roster = roster,
            ).isEmpty(),
        )
    }

    @Test fun rosterFallbackRespectsCustomDefaultAndHiddenInstalledManagers() {
        val customRoster = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, builtin = true, hide = true, hidden = true),
                HubManager("primary", "Primary", online = true, isDefault = true),
                HubManager("work", "Work", online = true),
                HubManager("installing-helper", "Installing", installing = "2026-11-19T12:10:00Z"),
            ),
            defaultId = "primary",
        )
        val sessions = listOf(
            agent("removed", "2026-11-19T11:55:00Z").copy(manager = "removed"),
            agent("installing", "2026-11-19T11:50:00Z").copy(manager = "installing-helper"),
            agent("unknown", "2026-11-19T11:45:00Z").copy(manager = "unknown"),
            agent("unstamped", "2026-11-19T11:40:00Z").copy(manager = null),
            agent("blank", "2026-11-19T11:35:00Z").copy(manager = ""),
            agent("primary-agent", "2026-11-19T11:30:00Z").copy(manager = "primary"),
            agent("builtin-agent", "2026-11-19T11:25:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("work-agent", "2026-11-19T11:20:00Z").copy(manager = "work"),
        )
        val machines = listOf(Machine("mac", online = true))

        val expectedPrimary = listOf("removed", "installing", "unknown", "unstamped", "blank", "primary-agent")
        assertEquals(expectedPrimary, meetingHandoffTargets(sessions, machines, owner = "primary", roster = customRoster).map { it.sessionId })
        assertEquals(expectedPrimary, meetingHandoffTargets(sessions, machines, owner = null, roster = customRoster).map { it.sessionId })
        // Installed non-default managers (including a hidden built-in) keep only their own sessions.
        assertEquals(listOf("builtin-agent"), meetingHandoffTargets(sessions, machines, owner = ManagerRoster.ASSISTANT_MANAGER, roster = customRoster).map { it.sessionId })
        assertEquals(listOf("work-agent"), meetingHandoffTargets(sessions, machines, owner = "work", roster = customRoster).map { it.sessionId })
    }

    @Test fun emptyRosterAndUnlistedPageOwnerStaySafelyIsolated() {
        val sessions = listOf(
            agent("unstamped", "2026-11-19T11:50:00Z").copy(manager = null),
            agent("default-explicit", "2026-11-19T11:40:00Z").copy(manager = ManagerRoster.ASSISTANT_MANAGER),
            agent("work-agent", "2026-11-19T11:30:00Z").copy(manager = "work"),
            agent("removed-agent", "2026-11-19T11:20:00Z").copy(manager = "removed"),
        )
        val machines = listOf(Machine("mac", online = true))

        // An empty roster has no installed entries to remap against; preserve exact owner scoping without leaking.
        val emptyRoster = ManagerRoster()
        assertEquals(
            listOf("unstamped", "default-explicit"),
            meetingHandoffTargets(sessions, machines, owner = null, roster = emptyRoster).map { it.sessionId },
        )
        assertEquals(
            listOf("work-agent"),
            meetingHandoffTargets(sessions, machines, owner = "work", roster = emptyRoster).map { it.sessionId },
        )

        // When a non-empty roster no longer lists the page's fixed owner, do not leak default or other assistants' sessions.
        val loadedRoster = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
                HubManager("work", "Work", online = true),
                HubManager("installing-helper", "Installing", installing = "2026-11-19T12:10:00Z"),
            ),
            defaultId = "assistant",
        )
        assertTrue(meetingHandoffTargets(sessions, machines, owner = "removed", roster = loadedRoster).isEmpty())
        assertTrue(meetingHandoffTargets(sessions, machines, owner = "installing-helper", roster = loadedRoster).isEmpty())
    }

    private fun recording(
        minutes: RecordingMinutes? = RecordingMinutes(points = listOf(MinutesItem("Ship it"))),
        segments: List<KnowledgeSegment> = emptyList(),
        chars: Int? = null,
        endedAt: String? = "2026-11-19T11:00:00Z",
        updated: String? = null,
        trimmed: Boolean = false,
        room: String? = null,
        kind: String = "recordings",
        allDay: Boolean = false,
    ) = KnowledgeDetail(kind, "r1", "data/recordings/r1", meta = buildJsonObject {
        put("started_at", "2026-11-19T10:00:00Z")
        if (allDay) put("kind", "day")
        endedAt?.let { put("ended_at", it) }
        updated?.let { put("updated", it) }
        chars?.let { put("chars", it) }
        if (trimmed) put("trimmed_at", "2026-11-19T11:30:00Z")
        room?.let { put("room", buildJsonObject { put("state", it) }) }
    }, segments = segments, minutes = minutes)
}

/** Verifies KnowledgeDetailScreen isolates meeting handoff visibility and targets to the page's fixed owner. */
@OptIn(ExperimentalTestApi::class)
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1100dp-xhdpi")
class MeetingHandoffOwnerScopeScreenTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()
    private val entry: SemanticsMatcher = hasText("Hand to Agent…") or hasContentDescription("Hand to Agent")

    private val roster = ManagerRoster(
        managers = listOf(
            HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
            HubManager("work", "Work", online = true),
            HubManager("personal", "Personal", online = true),
        ),
        defaultId = "assistant",
    )

    @After fun resetChoice() {
        AssistantManagerChoice.reset()
    }

    @Test fun pageKeepsFixedOwnerTargetsEvenAfterGlobalAssistantSwitch() {
        AssistantManagerChoice.choose("hub", "work", "assistant")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac", sessionId = "unstamped", title = "Legacy Default Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = null),
                Session(machineId = "mac", sessionId = "default-agent", title = "Default Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = "assistant"),
                Session(machineId = "mac", sessionId = "work-agent", title = "Work Agent", status = "idle", updatedAt = "2026-11-19T11:30:00Z", manager = "work"),
                Session(machineId = "mac", sessionId = "personal-agent", title = "Personal Agent", status = "idle", updatedAt = "2026-11-19T11:20:00Z", manager = "personal"),
            ),
        )
        mount(owner = "work", sessions = sessions, roster = roster)
        // Switch the global assistant while the recording page stays open for "work".
        rule.runOnIdle { AssistantManagerChoice.choose("hub", "personal", "assistant") }

        rule.waitUntilExactlyOneExists(entry, 10_000)
        rule.onNode(entry).performClick()
        rule.waitUntilExactlyOneExists(hasText("Pick an Agent"), 10_000)
        rule.onNodeWithText("Work Agent").assertExists()
        rule.onAllNodes(hasText("Legacy Default Agent")).assertCountEquals(0)
        rule.onAllNodes(hasText("Default Agent")).assertCountEquals(0)
        rule.onAllNodes(hasText("Personal Agent")).assertCountEquals(0)
    }

    @Test fun buttonStaysHiddenWhenOnlyOtherAssistantsHaveAgents() {
        AssistantManagerChoice.choose("hub", "work", "assistant")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac", sessionId = "unstamped", title = "Legacy Default Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = null),
                Session(machineId = "mac", sessionId = "default-agent", title = "Default Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = "assistant"),
                Session(machineId = "mac", sessionId = "personal-agent", title = "Personal Agent", status = "idle", updatedAt = "2026-11-19T11:20:00Z", manager = "personal"),
            ),
        )
        mount(owner = "work", sessions = sessions, roster = roster)
        rule.waitUntilExactlyOneExists(hasText("Ask Persona"), 10_000)
        rule.onAllNodes(entry).assertCountEquals(0)
    }

    @Test fun customDefaultOwnerReceivesUnstampedSessionsAndExcludesOtherAssistants() {
        val customRoster = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, builtin = true),
                HubManager("primary", "Primary", online = true, isDefault = true),
                HubManager("work", "Work", online = true),
            ),
            defaultId = "primary",
        )
        AssistantManagerChoice.choose("hub", "work", "primary")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac", sessionId = "unstamped", title = "Unstamped Default Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = null),
                Session(machineId = "mac", sessionId = "builtin-agent", title = "Builtin Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = "assistant"),
                Session(machineId = "mac", sessionId = "work-agent", title = "Work Agent", status = "idle", updatedAt = "2026-11-19T11:30:00Z", manager = "work"),
            ),
        )
        mount(owner = "primary", sessions = sessions, roster = customRoster)
        rule.waitUntilExactlyOneExists(entry, 10_000)
        rule.onNode(entry).performClick()
        rule.waitUntilExactlyOneExists(hasText("Pick an Agent"), 10_000)
        rule.onNodeWithText("Unstamped Default Agent").assertExists()
        rule.onAllNodes(hasText("Builtin Agent")).assertCountEquals(0)
        rule.onAllNodes(hasText("Work Agent")).assertCountEquals(0)
    }

    @Test fun defaultOwnerIncludesUnlistedRemovedAndInstallingAgentsFromRosterFallback() {
        val rosterWithInstalling = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
                HubManager("work", "Work", online = true),
                HubManager("installing-helper", "Installing Helper", installing = "2026-11-19T12:10:00Z"),
            ),
            defaultId = "assistant",
        )
        AssistantManagerChoice.choose("hub", null, "assistant")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac", sessionId = "removed-agent", title = "Removed Manager Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = "removed"),
                Session(machineId = "mac", sessionId = "installing-agent", title = "Installing Manager Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = "installing-helper"),
                Session(machineId = "mac", sessionId = "unknown-agent", title = "Unknown Manager Agent", status = "idle", updatedAt = "2026-11-19T11:30:00Z", manager = "unknown"),
                Session(machineId = "mac", sessionId = "work-agent", title = "Work Agent", status = "idle", updatedAt = "2026-11-19T11:20:00Z", manager = "work"),
            ),
        )
        mount(owner = "assistant", sessions = sessions, roster = rosterWithInstalling)

        rule.waitUntilExactlyOneExists(entry, 10_000)
        rule.onNode(entry).performClick()
        rule.waitUntilExactlyOneExists(hasText("Pick an Agent"), 10_000)
        rule.onNodeWithText("Removed Manager Agent").assertExists()
        rule.onNodeWithText("Installing Manager Agent").assertExists()
        rule.onNodeWithText("Unknown Manager Agent").assertExists()
        rule.onAllNodes(hasText("Work Agent")).assertCountEquals(0)
    }

    @Test fun nonDefaultOwnerStillExcludesUnlistedRemovedAndInstallingAgents() {
        val rosterWithInstalling = ManagerRoster(
            managers = listOf(
                HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
                HubManager("work", "Work", online = true),
                HubManager("installing-helper", "Installing Helper", installing = "2026-11-19T12:10:00Z"),
            ),
            defaultId = "assistant",
        )
        AssistantManagerChoice.choose("hub", "work", "assistant")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac", sessionId = "removed-agent", title = "Removed Manager Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = "removed"),
                Session(machineId = "mac", sessionId = "installing-agent", title = "Installing Manager Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = "installing-helper"),
                Session(machineId = "mac", sessionId = "unknown-agent", title = "Unknown Manager Agent", status = "idle", updatedAt = "2026-11-19T11:30:00Z", manager = "unknown"),
            ),
        )
        mount(owner = "work", sessions = sessions, roster = rosterWithInstalling)
        rule.waitUntilExactlyOneExists(hasText("Ask Persona"), 10_000)
        rule.onAllNodes(entry).assertCountEquals(0)
    }

    @Test fun differentHubGroupDoesNotApplyPrimaryRosterFallback() {
        AssistantManagerChoice.choose("hub", null, "assistant")
        val sessions = OwnerScopeSessions(
            agents = listOf(
                Session(machineId = "mac~g1234abcd", sessionId = "group-work", title = "Group Work Agent", status = "idle", updatedAt = "2026-11-19T11:50:00Z", manager = "remote-work"),
                Session(machineId = "mac~g1234abcd", sessionId = "group-default", title = "Group Default Agent", status = "idle", updatedAt = "2026-11-19T11:40:00Z", manager = null),
            ),
            machineList = listOf(Machine("mac~g1234abcd", name = "Group Mac", online = true)),
        )
        // Primary roster does not list "remote-work", but this page belongs to namespace "g1234abcd" != LocalManagerGroup (null).
        mount(owner = "assistant", sessions = sessions, roster = roster, namespace = "g1234abcd")

        rule.waitUntilExactlyOneExists(entry, 10_000)
        rule.onNode(entry).performClick()
        rule.waitUntilExactlyOneExists(hasText("Pick an Agent"), 10_000)
        rule.onNodeWithText("Group Default Agent").assertExists()
        rule.onAllNodes(hasText("Group Work Agent")).assertCountEquals(0)
    }

    private fun mount(owner: String?, sessions: OwnerScopeSessions, roster: ManagerRoster?, namespace: String? = null) {
        val repository = OwnerScopeKnowledge()
        val connection = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repository) }
        val model = KnowledgeDetailViewModel(
            KnowledgeKind.Recordings,
            "r1",
            connection,
            OwnerScopeNoSender,
            owner = owner,
            sessions = sessions,
            namespace = namespace,
        )
        val navigator = OwnerScopeNavigator()
        rule.setContent {
            CompositionLocalProvider(LocalManagerRoster provides roster) {
                PersonaTheme(reduceMotion = true) {
                    KnowledgeDetailScreen(model, navigator, openLinkInApp = {})
                }
            }
        }
    }
}

private class OwnerScopeKnowledge : KnowledgeRepository {
    override val scope = HubScope("demo", "handoff-owner-scope")

    override suspend fun list(kind: KnowledgeKind, tag: String?) = KnowledgeList()
    override suspend fun search(query: String) = emptyList<KnowledgeHit>()
    override suspend fun detail(kind: KnowledgeKind, id: String) = KnowledgeDetail(
        "recordings",
        id,
        "data/recordings/$id",
        meta = buildJsonObject {
            put("title", "Weekly sync")
            put("started_at", "2026-11-19T10:00:00Z")
            put("ended_at", "2026-11-19T11:00:00Z")
            put("chars", 20)
        },
        segments = listOf(KnowledgeSegment(text = "A retained transcript")),
        minutes = RecordingMinutes(points = listOf(MinutesItem("Ship it"))),
    )

    override suspend fun handOff(id: String, request: MeetingHandoffRequest): MeetingHandoff =
        MeetingHandoff("made-1", "2026-11-19T12:00:00Z", request.machineId, request.sessionId, request.title, request.transcript, "sent")
}

private class OwnerScopeSessions(
    agents: List<Session>,
    machineList: List<Machine> = listOf(Machine("mac", name = "Work Mac", online = true)),
) : SessionsRepository {
    override val machines = MutableStateFlow(machineList)
    override val sessions = MutableStateFlow(agents)
    override suspend fun refresh() = Unit
}

private class OwnerScopeNavigator : Navigator {
    override fun navigate(key: NavKey) = Unit
    override fun back() = Unit
    override fun selectTab(tab: AppTab) = Unit
}

private object OwnerScopeNoSender : MainConversationSender {
    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
}
