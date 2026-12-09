package persona.core.data

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.AssistantSettingsChangedEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.SessionsRepository

@OptIn(ExperimentalCoroutinesApi::class)
class AssistantIntegrationsV2RepositoryTest {
    @After fun reset() = AssistantManagerChoice.reset()

    private class FakeTransport(
        var payloadFor: (String?) -> JsonObject,
    ) : InboxAssistantTransport {
        override val scope = "scope"
        override suspend fun assistantOf(manager: String?): JsonObject = payloadFor(manager)
        override suspend fun assistant(): JsonObject = payloadFor(null)
        override suspend fun pins(): JsonObject = buildJsonObject { put("sessions", buildJsonArray { }) }
        override suspend fun createConversation(main: Boolean): JsonObject = error("unused")
        override suspend fun inbox(): JsonObject = error("unused")
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = error("unused")
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = error("unused")
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = error("unused")
        override suspend fun mutes(): JsonObject = error("unused")
        override suspend fun media(ref: String): ByteArray = error("unused")
    }

    private fun assistantJson(manager: String?, integrationsV2: JsonElement?): JsonObject = buildJsonObject {
        put("machine_id", "mac")
        put("main", "${manager ?: "assistant"}-main")
        if (integrationsV2 != null) put("integrations_v2", integrationsV2)
        put("conversations", buildJsonArray { })
    }

    private fun sessions(): SessionsRepository = object : SessionsRepository {
        override val machines: StateFlow<List<Machine>> = MutableStateFlow(emptyList())
        override val sessions: StateFlow<List<Session>> = MutableStateFlow(emptyList())
        override suspend fun refresh() = Unit
    }

    private fun connection(transport: InboxAssistantTransport): InboxAssistantConnection = object : InboxAssistantConnection {
        override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
    }

    @Test fun collaborationRolesUpdateOnlyOnEventsForTheSelectedAssistant() = runTest {
        var enabled: Boolean? = false
        val reads = mutableListOf<String?>()
        val transport = FakeTransport { manager ->
            reads += manager
            buildJsonObject {
                put("conversations", buildJsonArray { })
                enabled?.let { put("collaboration_roles", it) }
            }
        }
        val events = MutableSharedFlow<AssistantSettingsChangedEvent>(extraBufferCapacity = 1)
        AssistantManagerChoice.choose("hub", "work", "assistant")
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(connection(transport), sessions(), bgScope, events = events)
        bgScope.advanceUntilIdle()
        assertEquals(listOf("work"), reads)
        assertFalse(repo.assistant.value.collaborationRolesEnabled)

        enabled = true
        events.tryEmit(AssistantSettingsChangedEvent("assistant"))
        bgScope.advanceUntilIdle()
        assertEquals(listOf("work"), reads)
        events.tryEmit(AssistantSettingsChangedEvent("work"))
        bgScope.advanceUntilIdle()
        assertEquals(listOf("work", "work"), reads)
        assertTrue(repo.assistant.value.collaborationRolesEnabled)

        enabled = null
        events.tryEmit(AssistantSettingsChangedEvent("work"))
        bgScope.advanceUntilIdle()
        assertNull(repo.assistant.value.collaborationRoles)
        assertFalse(repo.assistant.value.collaborationRolesEnabled)
    }

    @Test fun decodesModernTrueFalseOlderHubAbsentAndMalformedSafely() = runTest {
        var payload: JsonElement? = JsonPrimitive(true)
        val transport = FakeTransport { assistantJson(it, payload) }
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(connection(transport), sessions(), bgScope)
        bgScope.advanceUntilIdle()

        repo.refresh()
        assertEquals(true, repo.assistant.value.integrationsV2)
        assertTrue(repo.assistant.value.unifiedIntegrationsEnabled)

        payload = JsonPrimitive(false)
        repo.refresh()
        assertEquals(false, repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)

        // Older hub omits integrations_v2 completely -> safe degradation to false.
        payload = null
        repo.refresh()
        assertNull(repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)

        // Explicit null or malformed non-boolean value -> safe degradation to false.
        payload = JsonNull
        repo.refresh()
        assertNull(repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)

        payload = JsonPrimitive("true")
        repo.refresh()
        assertNull(repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)
    }

    @Test fun isolatesIntegrationsV2PerAssistantAcrossSwitches() = runTest {
        val byManager = mutableMapOf<String?, JsonElement?>(
            "assistant" to JsonPrimitive(true),
            "work" to JsonPrimitive(false),
            "legacy" to null,
        )
        val transport = FakeTransport { manager -> assistantJson(manager, byManager[manager]) }
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(connection(transport), sessions(), bgScope)
        bgScope.advanceUntilIdle()

        repo.refresh()
        assertEquals("assistant", repo.assistant.value.managerId)
        assertTrue(repo.assistant.value.unifiedIntegrationsEnabled)

        AssistantManagerChoice.choose("hub", "work", "assistant")
        bgScope.advanceUntilIdle()
        repo.refresh()
        assertEquals("work", repo.assistant.value.managerId)
        assertEquals(false, repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)

        AssistantManagerChoice.choose("hub", "legacy", "assistant")
        bgScope.advanceUntilIdle()
        repo.refresh()
        assertEquals("legacy", repo.assistant.value.managerId)
        assertNull(repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)

        // Hub toggles work assistant ON -> refresh picks up immediately.
        byManager["work"] = JsonPrimitive(true)
        AssistantManagerChoice.choose("hub", "work", "assistant")
        bgScope.advanceUntilIdle()
        repo.refresh()
        assertEquals("work", repo.assistant.value.managerId)
        assertEquals(true, repo.assistant.value.integrationsV2)
        assertTrue(repo.assistant.value.unifiedIntegrationsEnabled)
    }

    @Test fun decodesAllFourLabsFlagsStrictlyAndAppliesConfirmedConfigPerAssistant() = runTest {
        val payloads = mutableMapOf<String?, JsonObject>(
            "assistant" to buildJsonObject {
                put("machine_id", "mac")
                put("main", "assistant-main")
                put("integrations_v2", true)
                put("todos_v2", false)
                put("timeline_highlights", true)
                put("agents_highlights", "true") // malformed string must degrade to null
                put("conversations", buildJsonArray { })
            },
            "work" to buildJsonObject {
                put("machine_id", "mac")
                put("main", "work-main")
                put("integrations_v2", false)
                put("todos_v2", true)
                put("conversations", buildJsonArray { })
            },
        )
        val transport = FakeTransport { manager -> payloads.getValue(manager) }
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(connection(transport), sessions(), bgScope)
        bgScope.advanceUntilIdle()

        repo.refresh()
        assertEquals(true, repo.assistant.value.integrationsV2)
        assertEquals(false, repo.assistant.value.todosV2)
        assertEquals(true, repo.assistant.value.timelineHighlights)
        assertNull(repo.assistant.value.agentsHighlights)

        // Immediate applyAssistantConfig updates selected assistant snapshot without waiting for refresh.
        repo.applyAssistantConfig(
            "assistant",
            AssistantConfig(
                manager = "assistant",
                integrationsV2 = false,
                todosV2 = true,
                timelineHighlights = false,
                agentsHighlights = true,
            ),
        )
        assertEquals(false, repo.assistant.value.integrationsV2)
        assertFalse(repo.assistant.value.unifiedIntegrationsEnabled)
        assertEquals(true, repo.assistant.value.todosV2)
        assertEquals(false, repo.assistant.value.timelineHighlights)
        assertEquals(true, repo.assistant.value.agentsHighlights)

        // Applying a config for another manager must not overwrite the currently selected assistant.
        repo.applyAssistantConfig(
            "work",
            AssistantConfig(
                manager = "work",
                integrationsV2 = true,
                todosV2 = false,
                timelineHighlights = true,
                agentsHighlights = false,
            ),
        )
        assertEquals("assistant", repo.assistant.value.managerId)
        assertEquals(false, repo.assistant.value.integrationsV2)
        assertEquals(true, repo.assistant.value.agentsHighlights)
    }
}
