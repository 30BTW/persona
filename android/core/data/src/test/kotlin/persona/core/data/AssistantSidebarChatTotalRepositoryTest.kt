package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.AssistantSettingsChangedEvent
import persona.core.contracts.DirectionsEvent
import persona.core.contracts.Hello
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.SessionsRepository

@OptIn(ExperimentalCoroutinesApi::class)
class AssistantSidebarChatTotalRepositoryTest {
    @After fun reset() = AssistantManagerChoice.reset()

    private class FakeTransport(
        override val scope: String = "hub-a",
        private val onDirections: suspend () -> JsonObject = { throw UnsupportedOperationException() },
        private val onAssistant: suspend (String?) -> JsonObject,
    ) : InboxAssistantTransport {
        override suspend fun directionsTreeOf(manager: String?, conversationHomes: Boolean) = onDirections()
        override suspend fun assistantOf(manager: String?): JsonObject = onAssistant(manager)
        override suspend fun assistant(): JsonObject = onAssistant(null)
        override suspend fun pins(): JsonObject = buildJsonObject { put("sessions", buildJsonArray { }) }
        override suspend fun createConversation(main: Boolean) = buildJsonObject {
            put("session", buildJsonObject {
                put("machine_id", "mac")
                put("session_id", "created")
                put("assistant", true)
            })
        }
        override suspend fun inbox(): JsonObject = error("unused")
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = error("unused")
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = error("unused")
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = error("unused")
        override suspend fun mutes(): JsonObject = error("unused")
        override suspend fun media(ref: String): ByteArray = error("unused")
    }

    private fun sessions(): SessionsRepository = object : SessionsRepository {
        override val machines: StateFlow<List<Machine>> = MutableStateFlow(emptyList())
        override val sessions: StateFlow<List<Session>> = MutableStateFlow(emptyList())
        override suspend fun refresh() = Unit
    }

    private fun assistantJson(count: Int?, chat: String? = null): JsonObject = buildJsonObject {
        put("machine_id", "mac")
        put("main", "main-1")
        put("conversations", buildJsonArray {
            if (chat != null) add(buildJsonObject {
                put("machine_id", "mac")
                put("session_id", chat)
                put("assistant", true)
            })
        })
        if (count != null) {
            put("sidebar", buildJsonObject { put("unarchived_chat_count", count) })
        }
    }

    // Like InboxModule, keep one transport for the lifetime of the repository, including across Hellos.
    private inner class FixedConnection(scope: TestScope) : InboxAssistantConnection {
        private val reads = ArrayDeque<Pair<String?, CompletableDeferred<JsonObject>>>()
        var directionsGate: CompletableDeferred<Unit>? = null
        var directions: JsonObject? = null
        val pendingReads get() = reads.size
        private val transport = FakeTransport(onDirections = {
            directionsGate?.await()
            directions ?: throw UnsupportedOperationException("Direction tree unavailable")
        }) { manager ->
            val reply = CompletableDeferred<JsonObject>()
            reads.addLast(manager to reply)
            reply.await()
        }
        override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val repo = RealAssistantRepository(this, sessions(), scope.backgroundScope, events = events)
        val total get() = repo.assistant.value.sidebarUnarchivedChatCount
        val chats get() = repo.assistant.value.conversations.map { it.sessionId }

        fun nextRead(expectedManager: String = "assistant"): CompletableDeferred<JsonObject> {
            val (manager, reply) = reads.removeFirst()
            assertEquals(expectedManager, manager)
            return reply
        }
    }

    private fun TestScope.connected(): FixedConnection {
        val connection = FixedConnection(this)
        runCurrent()
        connection.nextRead().complete(assistantJson(5, "cached"))
        runCurrent()
        assertEquals(5, connection.total)
        return connection
    }

    @Test fun returningToCachedManagerKeepsChatsButWaitsForItsNewTotal() = runTest {
        val connection = connected()
        AssistantManagerChoice.pick("work")
        runCurrent()
        connection.nextRead("work").complete(assistantJson(12))
        runCurrent()
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 8))
        runCurrent()
        assertEquals(12, connection.total)

        AssistantManagerChoice.pick(null)
        runCurrent()
        val slow = connection.nextRead()
        assertEquals(listOf("cached"), connection.chats)
        assertNull(connection.total)
        slow.complete(assistantJson(8))
        runCurrent()
        assertEquals(8, connection.total)
    }

    @Test fun rapidRoundTripRetiresTotalEvenWhenTheIntermediateChoiceIsConflated() = runTest {
        val connection = connected()
        AssistantManagerChoice.pick("work")
        AssistantManagerChoice.pick(null)
        runCurrent()
        assertEquals(listOf("cached"), connection.chats)
        assertNull(connection.total)
        connection.nextRead().complete(assistantJson(13))
        runCurrent()
        assertEquals(13, connection.total)
    }

    @Test fun pushBeforeRapidReturnRestoreSurvivesFailedRefresh() = runTest {
        val connection = connected()
        AssistantManagerChoice.pick("work")
        AssistantManagerChoice.pick(null)
        // Do not yield to the selection collector before delivering the new visit's push.
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 9))
        runCurrent()
        connection.nextRead().completeExceptionally(IllegalStateException("offline"))
        runCurrent()
        assertEquals(listOf("cached"), connection.chats)
        assertEquals(9, connection.total)
    }

    @Test fun failedReturnDoesNotResurrectCachedTotal() = runTest {
        val connection = connected()
        AssistantManagerChoice.pick("work")
        runCurrent()
        connection.nextRead("work").complete(assistantJson(12))
        runCurrent()
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 9))
        runCurrent()
        AssistantManagerChoice.pick(null)
        runCurrent()
        connection.nextRead().completeExceptionally(IllegalStateException("offline"))
        runCurrent()
        assertEquals(listOf("cached"), connection.chats)
        assertNull(connection.total)
    }

    @Test fun helloHidesTotalImmediatelyThroughSlowReadAndMissingField() = runTest {
        val connection = connected()
        connection.events.emit(Hello(hubId = "hub-a"))
        runCurrent()
        assertNull(connection.total)
        advanceTimeBy(500)
        val slow = connection.nextRead()
        assertEquals(listOf("cached"), connection.chats)
        assertNull(connection.total)
        slow.complete(assistantJson(null, "older-hub"))
        runCurrent()
        assertEquals(listOf("older-hub"), connection.chats)
        assertNull(connection.total)
    }

    @Test fun failedReconnectRejectsEarlierFullAndSettingsReads() = runTest {
        val connection = connected()
        backgroundScope.launch { connection.repo.refresh() }
        runCurrent()
        val oldFull = connection.nextRead()
        connection.events.emit(AssistantSettingsChangedEvent("assistant"))
        runCurrent()
        val oldSettings = connection.nextRead()
        connection.events.emit(Hello(hubId = "hub-a"))
        advanceTimeBy(500)
        connection.nextRead().completeExceptionally(IllegalStateException("offline"))
        runCurrent()
        assertNull(connection.total)
        oldFull.complete(assistantJson(6))
        runCurrent()
        assertNull(connection.total)
        oldSettings.complete(assistantJson(7))
        runCurrent()
        assertNull(connection.total)
    }

    @Test fun helloFencesOldReadEvenWhenTheTotalIsAlreadyUnknown() = runTest {
        val connection = FixedConnection(this)
        runCurrent()
        val startup = connection.nextRead()
        connection.events.emit(Hello(hubId = "hub-a"))
        runCurrent()
        startup.complete(assistantJson(6))
        runCurrent()
        assertNull(connection.total)
        advanceTimeBy(500)
        connection.nextRead().complete(assistantJson(0))
        runCurrent()
        assertEquals(0, connection.total)
    }

    @Test fun liveTotalBeforeDebouncedReconnectReadWinsOverItsSnapshot() = runTest {
        val connection = connected()
        val directions = CompletableDeferred<Unit>()
        connection.directionsGate = directions
        connection.events.emit(DirectionsEvent)
        runCurrent()
        connection.events.emit(Hello(hubId = "hub-a"))
        runCurrent()
        assertNull(connection.total)
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 0))
        runCurrent()
        assertEquals(0, connection.total)
        directions.complete(Unit)
        advanceTimeBy(500)
        connection.nextRead().complete(assistantJson(5, "fresh"))
        runCurrent()
        assertEquals(listOf("fresh"), connection.chats)
        assertEquals(0, connection.total)
        backgroundScope.launch { connection.repo.refresh() }
        runCurrent()
        connection.nextRead().complete(assistantJson(11))
        runCurrent()
        assertEquals(11, connection.total)
    }

    @Test fun settingsReplacingAPushLetsTheLaterReconnectSnapshotWin() = runTest {
        val connection = connected()
        connection.events.emit(Hello(hubId = "hub-a"))
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 8))
        runCurrent()
        assertEquals(8, connection.total)
        connection.events.emit(AssistantSettingsChangedEvent("assistant"))
        runCurrent()
        connection.nextRead().complete(assistantJson(9))
        runCurrent()
        assertEquals(9, connection.total)
        advanceTimeBy(300)
        connection.nextRead().complete(assistantJson(8))
        runCurrent()
        assertEquals(8, connection.total)
    }

    private fun treeWithMissingChat() = buildJsonObject {
        put("directions", buildJsonArray { add(buildJsonObject { put("id", "new-chat") }) })
    }

    @Test fun earlyMissingDirectionSharesTheSuccessfulReconnectRead() = runTest {
        val connection = connected()
        connection.directions = treeWithMissingChat()
        connection.events.emit(Hello(hubId = "hub-a"))
        runCurrent()
        assertEquals(listOf("new-chat"), connection.repo.assistant.value.leaders)
        assertEquals(0, connection.pendingReads)
        advanceTimeBy(300)
        connection.nextRead().complete(assistantJson(6, "new-chat"))
        runCurrent()
        assertEquals(listOf("new-chat"), connection.chats)
        assertEquals(0, connection.pendingReads)
    }

    @Test fun lateMissingDirectionRecoversAfterTheReconnectReadFails() = runTest {
        val connection = connected()
        val tree = CompletableDeferred<Unit>()
        connection.directionsGate = tree
        connection.directions = treeWithMissingChat()
        connection.events.emit(Hello(hubId = "hub-a"))
        advanceTimeBy(260)
        connection.nextRead().completeExceptionally(IllegalStateException("offline"))
        advanceTimeBy(40)
        assertEquals(0, connection.pendingReads)
        tree.complete(Unit)
        runCurrent()
        assertEquals(listOf("new-chat"), connection.repo.assistant.value.leaders)
        assertEquals(1, connection.pendingReads)
        connection.nextRead().complete(assistantJson(6, "new-chat"))
        runCurrent()
        assertEquals(listOf("new-chat"), connection.chats)
        assertEquals(6, connection.total)
        assertEquals(0, connection.pendingReads)
    }

    @Test fun missingChatRecoveryWaitsForACompetingRefreshThatAlsoFails() = runTest {
        val connection = connected()
        connection.directions = treeWithMissingChat()
        connection.events.emit(Hello(hubId = "hub-a"))
        advanceTimeBy(300)
        val reconnect = connection.nextRead()
        backgroundScope.launch {
            val failure = runCatching { connection.repo.refresh() }.exceptionOrNull()
            assertEquals("second read failed", failure?.message)
        }
        runCurrent()
        val competing = connection.nextRead()
        reconnect.completeExceptionally(IllegalStateException("offline"))
        runCurrent()
        assertEquals(0, connection.pendingReads)
        competing.completeExceptionally(IllegalStateException("second read failed"))
        runCurrent()
        assertEquals(1, connection.pendingReads)
        connection.nextRead().complete(assistantJson(6, "new-chat"))
        runCurrent()
        assertEquals(listOf("new-chat"), connection.chats)
        assertEquals(0, connection.pendingReads)
    }

    @Test fun creationDuringColdStartCannotRestoreAPreHelloConfigTotal() = runTest {
        val connection = FixedConnection(this)
        runCurrent()
        val startup = connection.nextRead()
        backgroundScope.launch { connection.repo.startConversation() }
        runCurrent()
        val config = connection.nextRead()
        connection.events.emit(Hello(hubId = "hub-a"))
        runCurrent()
        config.complete(assistantJson(7))
        runCurrent()
        assertEquals(listOf("created"), connection.chats)
        assertNull(connection.total)
        startup.complete(assistantJson(5))
        runCurrent()
        assertNull(connection.total)
    }

    @Test fun liveTotalDuringReconnectReadSurvivesLateResponses() = runTest {
        val connection = connected()
        backgroundScope.launch { connection.repo.refresh() }
        runCurrent()
        val old = connection.nextRead()
        connection.events.emit(Hello(hubId = "hub-a"))
        advanceTimeBy(500)
        val reconnect = connection.nextRead()
        connection.events.emit(AssistantSettingsChangedEvent("assistant", sidebarUnarchivedChatCount = 9))
        runCurrent()
        assertEquals(9, connection.total)
        reconnect.complete(assistantJson(null))
        runCurrent()
        assertEquals(9, connection.total)
        old.complete(assistantJson(6))
        runCurrent()
        assertEquals(9, connection.total)
    }

    @Test fun decodesExplicitZeroAndOmitsOlderHubMissingSidebarWithoutReloadOnSidebarPush() = runTest {
        val reads = mutableListOf<String?>()
        var serverCount: Int? = 0
        val transport = FakeTransport { manager ->
            reads += manager
            assistantJson(serverCount)
        }
        val currentTransport = MutableStateFlow<InboxAssistantTransport?>(transport)
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(
            object : InboxAssistantConnection { override val current: StateFlow<InboxAssistantTransport?> = currentTransport },
            sessions(),
            bgScope,
            events = events,
        )
        bgScope.advanceUntilIdle()
        assertEquals(listOf("assistant"), reads)
        assertEquals(0, repo.assistant.value.sidebarUnarchivedChatCount)

        // Live sidebar push updates the count in place without issuing another HTTP read.
        events.tryEmit(AssistantSettingsChangedEvent(manager = "assistant", sidebarUnarchivedChatCount = 7))
        bgScope.advanceUntilIdle()
        assertEquals(7, repo.assistant.value.sidebarUnarchivedChatCount)
        assertEquals(listOf("assistant"), reads)

        // Default manager also accepts an empty/null manager stamp on sidebar pushes.
        events.tryEmit(AssistantSettingsChangedEvent(manager = null, sidebarUnarchivedChatCount = 0))
        bgScope.advanceUntilIdle()
        assertEquals(0, repo.assistant.value.sidebarUnarchivedChatCount)
        assertEquals(listOf("assistant"), reads)

        // Malformed sidebar push (null count with isSidebarUpdate = true) must neither clobber nor reload.
        events.tryEmit(AssistantSettingsChangedEvent(manager = "assistant", sidebarUnarchivedChatCount = null, isSidebarUpdate = true))
        bgScope.advanceUntilIdle()
        assertEquals(0, repo.assistant.value.sidebarUnarchivedChatCount)
        assertEquals(listOf("assistant"), reads)

        // Reconnect against an older hub omitting `sidebar` clears the count back to null.
        serverCount = null
        currentTransport.value = null
        bgScope.advanceUntilIdle()
        assertNull(repo.assistant.value.sidebarUnarchivedChatCount)
        currentTransport.value = transport
        bgScope.advanceUntilIdle()
        assertNull(repo.assistant.value.sidebarUnarchivedChatCount)
    }

    @Test fun isolatesTotalsAcrossManagersAndPreventsStaleRefreshFromOverwritingLivePush() = runTest {
        val reads = mutableListOf<String?>()
        val refreshGate = CompletableDeferred<Unit>()
        var blockNextWorkRead = false
        val serverCounts = mutableMapOf<String?, Int?>(
            "assistant" to 5,
            "work" to 12,
        )
        val transport = FakeTransport { manager ->
            reads += manager
            if (manager == "work" && blockNextWorkRead) {
                blockNextWorkRead = false
                refreshGate.await()
            }
            assistantJson(serverCounts[manager])
        }
        val currentTransport = MutableStateFlow<InboxAssistantTransport?>(transport)
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val bgScope = TestScope(StandardTestDispatcher(testScheduler))
        val repo = RealAssistantRepository(
            object : InboxAssistantConnection { override val current: StateFlow<InboxAssistantTransport?> = currentTransport },
            sessions(),
            bgScope,
            events = events,
        )
        bgScope.advanceUntilIdle()
        assertEquals(5, repo.assistant.value.sidebarUnarchivedChatCount)

        // Push for non-selected manager "work" must not leak into "assistant".
        events.tryEmit(AssistantSettingsChangedEvent(manager = "work", sidebarUnarchivedChatCount = 99))
        bgScope.advanceUntilIdle()
        assertEquals(5, repo.assistant.value.sidebarUnarchivedChatCount)

        // Switching to "work" clears previous manager's count before work's response lands.
        blockNextWorkRead = true
        AssistantManagerChoice.choose("hub-a", "work", "assistant")
        bgScope.advanceUntilIdle()
        assertEquals("work", repo.assistant.value.managerId)
        assertNull(repo.assistant.value.sidebarUnarchivedChatCount)

        // A live push arriving for "work" while initial refresh is still in flight wins over the older read.
        events.tryEmit(AssistantSettingsChangedEvent(manager = "assistant", sidebarUnarchivedChatCount = 2))
        events.tryEmit(AssistantSettingsChangedEvent(manager = "work", sidebarUnarchivedChatCount = 15))
        bgScope.advanceUntilIdle()
        assertEquals(15, repo.assistant.value.sidebarUnarchivedChatCount)

        // Completing the older in-flight refresh (which carried stale 12) must keep 15.
        refreshGate.complete(Unit)
        bgScope.advanceUntilIdle()
        assertEquals(15, repo.assistant.value.sidebarUnarchivedChatCount)

        // Socket reconnect (Hello) triggers a fresh read whose newer server count reconciles cleanly.
        serverCounts["work"] = 11
        val helloJob = bgScope.launch {
            events.emit(Hello(hubId = "hub-a"))
        }
        bgScope.advanceTimeBy(500)
        bgScope.advanceUntilIdle()
        helloJob.join()
        assertEquals(11, repo.assistant.value.sidebarUnarchivedChatCount)
    }
}
