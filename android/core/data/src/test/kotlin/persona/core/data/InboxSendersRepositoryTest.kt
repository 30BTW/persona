package persona.core.data

import java.nio.file.Files
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.yield
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonArray
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.MessagingOutboundRequest
import persona.core.contracts.Resolution
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.LarkMention
import persona.core.contracts.api.ManagerPins
import persona.core.contracts.api.RequestManager
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.ReplyDelivery
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget
import persona.core.inbox.SuggestionAction
import persona.core.inbox.SuggestionOutcome
import persona.core.inbox.SuggestionRequest

@OptIn(ExperimentalCoroutinesApi::class)
class InboxSendersRepositoryTest {
    private class RecordingInboxTransport : InboxAssistantTransport {
        override val scope = "hub/generation"
        val inboxSenderCalls = AtomicInteger(0)
        val messagingSenderCalls = AtomicInteger(0)
        val suggestionCalls = CopyOnWriteArrayList<Pair<String, String?>>()
        val replySenderCalls = CopyOnWriteArrayList<String?>()
        val outboundRequests = CopyOnWriteArrayList<Triple<String, String, MessagingOutboundRequest>>()
        val recordedInboxManagers = CopyOnWriteArrayList<String?>()
        val recordedMessagingManagers = CopyOnWriteArrayList<String?>()
        var failInboxSenders404 = false
        var failInboxSenders502 = false
        var failSuggestion400 = false
        var failOutbound400 = false
        var failOutboundError: Throwable? = null
        var inboxSendersHandler: (suspend (Int, String, Long?) -> JsonObject)? = null
        var messagingSendersHandler: (suspend (Int, String, String, String?, String?, Boolean) -> JsonObject)? = null

        override suspend fun inbox(): JsonObject = buildJsonObject { put("items", JsonArray(emptyList())) }
        override suspend fun setDone(itemId: String, done: Boolean) = buildJsonObject { put("ok", true) }
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) =
            reply(itemId, feedId, text, clientId, emptyList(), null)
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String, mentions: List<LarkMention>) =
            reply(itemId, feedId, text, clientId, mentions, null)
        override suspend fun reply(
            itemId: String?,
            feedId: String?,
            text: String,
            clientId: String,
            mentions: List<LarkMention>,
            selectedSender: String?,
        ): JsonObject {
            replySenderCalls += selectedSender
            return buildJsonObject { put("ok", true); put("message_id", "m-1") }
        }
        override suspend fun inboxSenders(itemId: String, version: Long?): JsonObject {
            val callIndex = inboxSenderCalls.incrementAndGet()
            val ctx = currentCoroutineContext()
            val mgr = ctx[RequestManager]?.id ?: ctx[ManagerPins]?.manager(listOf("inbox", itemId, "senders"))
            recordedInboxManagers += mgr
            inboxSendersHandler?.let { return it(callIndex, itemId, version) }
            if (failInboxSenders404) throw HubFailure(HubError.Server, "Not found", status = 404)
            if (failInboxSenders502) throw HubFailure(HubError.Server, "Bad gateway", status = 502)
            return buildJsonObject {
                put("default_sender", "bot:${mgr ?: "default"}")
                putJsonArray("options") {
                    add(buildJsonObject {
                        put("key", "bot:${mgr ?: "default"}"); put("label", "Bot"); put("connector", "larkcli")
                        put("identity", "bot"); put("disabled", false)
                    })
                    add(buildJsonObject {
                        put("key", "user:1"); put("label", "Me"); put("connector", "lark")
                        put("identity", "user"); put("disabled", false)
                    })
                }
            }
        }
        override suspend fun messagingSenders(source: String, conversationId: String, account: String?, replyTo: String?, thread: Boolean): JsonObject {
            val callIndex = messagingSenderCalls.incrementAndGet()
            val ctx = currentCoroutineContext()
            val mgr = ctx[RequestManager]?.id ?: ctx[ManagerPins]?.manager(listOf("messaging", source, "conversations", conversationId, "senders"))
            recordedMessagingManagers += mgr
            messagingSendersHandler?.let { return it(callIndex, source, conversationId, account, replyTo, thread) }
            return buildJsonObject {
                put("default_sender", "user:${mgr ?: "default"}")
                putJsonArray("options") {
                    add(buildJsonObject {
                        put("key", "bot:${mgr ?: "default"}"); put("label", "Bot"); put("connector", "larkcli")
                        put("identity", "bot"); put("disabled", false)
                    })
                }
            }
        }
        override suspend fun sendMessagingOutbound(source: String, conversationId: String, request: MessagingOutboundRequest): JsonObject {
            outboundRequests += Triple(source, conversationId, request)
            failOutboundError?.let { throw it }
            if (failOutbound400) {
                throw HubFailure(HubError.Server, "sender unavailable", status = 400, code = "outbound_send_refused", delivered = "none")
            }
            return buildJsonObject { put("outcome", "sent"); put("message_ref", "ref-42") }
        }
        override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String): JsonObject =
            suggestion(itemId, version, action, text, clientId, null)
        override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String, selectedSender: String?): JsonObject {
            suggestionCalls += action to selectedSender
            if (failSuggestion400) {
                throw HubFailure(HubError.Server, "selected_sender invalid", status = 400, code = "invalid_sender_selection")
            }
            return buildJsonObject { put("ok", true) }
        }
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = buildJsonObject { put("messages", JsonArray(emptyList())) }
        override suspend fun assistant() = buildJsonObject {}
        override suspend fun createConversation(main: Boolean) = buildJsonObject {}
        override suspend fun pins() = buildJsonObject {}
        override suspend fun mutes() = buildJsonObject {}
        override suspend fun media(ref: String) = ByteArray(0)
    }

    private fun emptyInteractions(): InteractionCenter = object : InteractionCenter {
        override val pending = MutableStateFlow(emptyList<Interaction>())
        override suspend fun refresh() = Unit
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
    }

    @Test
    fun inboxSendersCachesAndInvalidatesAndFailsOpenOn404() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-test").toFile()
        val owner = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val transport = RecordingInboxTransport()
            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            val first = repo.inboxSenders("item-1", version = 2L)!!
            assertEquals("bot:default", first.defaultSender)
            assertEquals(2, first.options.size)
            assertEquals(1, transport.inboxSenderCalls.get())

            // Second call hits 30s cache.
            val cached = repo.inboxSenders("item-1", version = 2L)!!
            assertEquals("bot:default", cached.defaultSender)
            assertEquals(1, transport.inboxSenderCalls.get())

            // Force reload refreshes.
            repo.inboxSenders("item-1", version = 2L, force = true)
            assertEquals(2, transport.inboxSenderCalls.get())

            // 404 fails open returning null.
            transport.failInboxSenders404 = true
            assertNull(repo.inboxSenders("item-old", version = 1L))
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun suggestionConfirmForwardsSelectedSenderAndRejectNeverDoesAnd400InvalidatesCache() = runBlocking {
        val dir = Files.createTempDirectory("inbox-suggestion-sender-test").toFile()
        val owner = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val transport = RecordingInboxTransport()
            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            assertEquals(
                SuggestionOutcome.Done,
                repo.actOnSuggestion(SuggestionRequest("item-1", 1L, SuggestionAction.Confirm, "Hi", "cid-1", selectedSender = "user:1")),
            )
            assertEquals(
                SuggestionOutcome.Done,
                repo.actOnSuggestion(SuggestionRequest("item-1", 1L, SuggestionAction.Reject, null, "cid-2", selectedSender = "user:1")),
            )
            assertEquals(listOf("confirm" to "user:1", "reject" to null), transport.suggestionCalls.toList())

            // Warm cache, then trigger 400 invalid_sender_selection -> cache invalidated!
            repo.inboxSenders("item-1", 1L)
            assertEquals(1, transport.inboxSenderCalls.get())
            transport.failSuggestion400 = true
            val failed = runCatching {
                repo.actOnSuggestion(SuggestionRequest("item-1", 1L, SuggestionAction.Confirm, "Hi", "cid-3", selectedSender = "bot:1"))
            }.exceptionOrNull()
            assertTrue(failed is HubFailure)
            // Next non-forced read refetches after invalidation.
            repo.inboxSenders("item-1", 1L)
            assertEquals(2, transport.inboxSenderCalls.get())
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun inboxReplyAndMessagingOutboundForwardSelectedSenderAndRefuseOn400() = runBlocking {
        val dir = Files.createTempDirectory("inbox-outbound-sender-test").toFile()
        val owner = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val transport = RecordingInboxTransport()
            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            repo.reply(ReplyTarget.Inbox("item-2"), ReplyRequest("Hello", "cid-inbox", selectedSender = "bot:1"))
            assertEquals(listOf("bot:1"), transport.replySenderCalls.toList())

            repo.reply(
                ReplyTarget.Lark("oc_demo_1"),
                ReplyRequest(
                    text = "Hi @Alice",
                    clientId = "cid-lark-1",
                    mentions = listOf(LarkMention("u1", "Alice")),
                    selectedSender = "bot:1",
                    outboundConversationId = "oc_demo_1",
                    outboundSource = "lark",
                ),
            )
            assertEquals(1, transport.outboundRequests.size)
            val (src, conv, req) = transport.outboundRequests.single()
            assertEquals("lark", src)
            assertEquals("oc_demo_1", conv)
            assertEquals("bot:1", req.selectedSender)
            assertEquals("u1", req.mentions?.single()?.ref)

            // 400 outbound_send_refused marks outbox Refused (never Unknown) so retry with another sender is allowed.
            transport.failOutbound400 = true
            val failed = runCatching {
                repo.reply(
                    ReplyTarget.Lark("oc_demo_1"),
                    ReplyRequest("Retry", "cid-lark-2", selectedSender = "bot:1", outboundConversationId = "oc_demo_1", outboundSource = "lark"),
                )
            }
            assertTrue("Expected 400 outbound refusal to throw", failed.isFailure)
            assertEquals(ReplyDelivery.Refused, repo.replyStatus(ReplyTarget.Lark("oc_demo_1"), "cid-lark-2"))

            // delivered == "unknown" must NEVER be classified as Refused (risk of double-send) and must NOT invalidate senders!
            transport.failOutbound400 = false
            repo.messagingSenders("lark", "oc_demo_1")
            assertEquals(1, transport.messagingSenderCalls.get())
            transport.failOutboundError = HubFailure(HubError.Server, "ambiguous", status = 400, code = "outbound_send_refused", delivered = "unknown")
            val unknownFailed = runCatching {
                repo.reply(
                    ReplyTarget.Lark("oc_demo_1"),
                    ReplyRequest("Ambiguous", "cid-lark-unknown", selectedSender = "bot:default", outboundConversationId = "oc_demo_1", outboundSource = "lark"),
                )
            }
            assertTrue(unknownFailed.isFailure)
            assertEquals(ReplyDelivery.Unknown, repo.replyStatus(ReplyTarget.Lark("oc_demo_1"), "cid-lark-unknown"))
            // Cache was NOT invalidated by delivered == "unknown"
            repo.messagingSenders("lark", "oc_demo_1")
            assertEquals(1, transport.messagingSenderCalls.get())

            // 503 inbox_send_unrecorded (delivered="none") must NOT invalidate senders cache either.
            transport.failOutboundError = HubFailure(HubError.Server, "unrecorded", status = 503, code = "inbox_send_unrecorded", delivered = "none")
            val unrecordedFailed = runCatching {
                repo.reply(
                    ReplyTarget.Lark("oc_demo_1"),
                    ReplyRequest("Unrecorded", "cid-lark-503", selectedSender = "bot:default", outboundConversationId = "oc_demo_1", outboundSource = "lark"),
                )
            }
            assertTrue(unrecordedFailed.isFailure)
            repo.messagingSenders("lark", "oc_demo_1")
            assertEquals(1, transport.messagingSenderCalls.get())
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun multiManagerPropagationNormalizedCacheKeysSynchronousInvalidationAndTransient502Rethrows() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-multi-mgr-test").toFile()
        val owner = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val transport = RecordingInboxTransport()
            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            val pinsA = ManagerPins.of(listOf(listOf("messaging"), listOf("inbox", "item-m")), "mgr-a")!!
            val pinsB = ManagerPins.of(listOf(listOf("messaging"), listOf("inbox", "item-m")), "mgr-b")!!

            val inboxA = withContext(pinsA) { repo.inboxSenders("item-m", version = 1L) }!!
            val inboxB = withContext(pinsB) { repo.inboxSenders("item-m", version = 1L) }!!
            assertEquals("bot:mgr-a", inboxA.defaultSender)
            assertEquals("bot:mgr-b", inboxB.defaultSender)
            assertEquals(listOf("mgr-a", "mgr-b"), transport.recordedInboxManagers.toList())
            assertEquals("bot:mgr-a", repo.peekInboxSenders("item-m", 1L, manager = "mgr-a")?.defaultSender)
            assertEquals("bot:mgr-b", repo.peekInboxSenders("item-m", 1L, manager = "mgr-b")?.defaultSender)

            // Normalized trimmed account/replyTo hit the SAME cache entry, while distinct managers stay isolated.
            val msgA1 = withContext(pinsA) { repo.messagingSenders("lark", "conv-1", account = " acct ", replyTo = " msg-1 ") }!!
            val msgA2 = withContext(pinsA) { repo.messagingSenders("lark", "conv-1", account = "acct", replyTo = "msg-1") }!!
            assertEquals("user:mgr-a", msgA1.defaultSender)
            assertEquals("user:mgr-a", msgA2.defaultSender)
            assertEquals(1, transport.messagingSenderCalls.get())

            val msgB = withContext(RequestManager("mgr-b")) { repo.messagingSenders("lark", "conv-1", account = "acct", replyTo = "msg-1") }!!
            assertEquals("user:mgr-b", msgB.defaultSender)
            assertEquals(2, transport.messagingSenderCalls.get())
            assertEquals(listOf("mgr-a", "mgr-b"), transport.recordedMessagingManagers.toList())

            // Synchronous invalidation immediately clears peek cache without coroutine race.
            repo.invalidateMessagingSenders("lark", "conv-1")
            assertNull(repo.peekMessagingSenders("lark", "conv-1", account = "acct", replyTo = "msg-1", manager = "mgr-a"))

            // Transient 502 rethrows (unlike 404 fail-open null) so UI keeps prior non-null snapshot.
            transport.failInboxSenders502 = true
            val transientErr = runCatching { repo.inboxSenders("item-m", version = 1L, force = true) }.exceptionOrNull()
            assertTrue("Expected transient 502 to propagate instead of returning null", transientErr is HubFailure && transientErr.status == 502)
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    private fun sendersJson(defaultKey: String, label: String): JsonObject = buildJsonObject {
        put("default_sender", defaultKey)
        putJsonArray("options") {
            add(buildJsonObject {
                put("key", defaultKey)
                put("label", label)
                put("connector", "lark")
                put("identity", "user")
                put("disabled", false)
            })
        }
    }

    @Test
    fun staleInFlightAfterInvalidateAndRefreshNeverOverwritesFreshCache() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-stale-overwrite-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val transport = RecordingInboxTransport()
            val inboxAStarted = CompletableDeferred<Unit>()
            val inboxARelease = CompletableDeferred<JsonObject>()
            transport.inboxSendersHandler = { callIndex, _, _ ->
                if (callIndex == 1) {
                    inboxAStarted.complete(Unit)
                    inboxARelease.await()
                } else {
                    sendersJson("user:fresh-inbox", "Fresh Inbox")
                }
            }

            val msgAStarted = CompletableDeferred<Unit>()
            val msgARelease = CompletableDeferred<JsonObject>()
            transport.messagingSendersHandler = { callIndex, _, _, _, _, _ ->
                if (callIndex == 1) {
                    msgAStarted.complete(Unit)
                    msgARelease.await()
                } else {
                    sendersJson("user:fresh-msg", "Fresh Msg")
                }
            }

            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            // 1. Inbox senders: A suspends -> invalidate -> B completes fresh -> A completes late.
            val inboxA = owner.async { repo.inboxSenders("item-race", version = 1L) }
            inboxAStarted.await()
            repo.invalidateInboxSenders("item-race")

            val inboxB = repo.inboxSenders("item-race", version = 1L)!!
            assertEquals("user:fresh-inbox", inboxB.defaultSender)
            assertEquals("user:fresh-inbox", repo.peekInboxSenders("item-race", version = 1L)?.defaultSender)

            inboxARelease.complete(sendersJson("bot:stale-inbox", "Stale Inbox"))
            assertEquals("bot:stale-inbox", inboxA.await()?.defaultSender)

            assertEquals("user:fresh-inbox", repo.peekInboxSenders("item-race", version = 1L)?.defaultSender)
            val inboxAfter = repo.inboxSenders("item-race", version = 1L)!!
            assertEquals("user:fresh-inbox", inboxAfter.defaultSender)
            assertEquals(2, transport.inboxSenderCalls.get())

            // 2. Messaging senders: A suspends -> force refresh B completes fresh -> A completes late.
            val msgA = owner.async { repo.messagingSenders("lark", "conv-race") }
            msgAStarted.await()

            val msgB = repo.messagingSenders("lark", "conv-race", force = true)!!
            assertEquals("user:fresh-msg", msgB.defaultSender)
            assertEquals("user:fresh-msg", repo.peekMessagingSenders("lark", "conv-race")?.defaultSender)

            msgARelease.complete(sendersJson("bot:stale-msg", "Stale Msg"))
            assertEquals("bot:stale-msg", msgA.await()?.defaultSender)

            assertEquals("user:fresh-msg", repo.peekMessagingSenders("lark", "conv-race")?.defaultSender)
            val msgAfter = repo.messagingSenders("lark", "conv-race")!!
            assertEquals("user:fresh-msg", msgAfter.defaultSender)
            assertEquals(2, transport.messagingSenderCalls.get())
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun staleInFlightAfterInvalidateAloneNeverRepopulatesCache() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-invalidate-alone-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val transport = RecordingInboxTransport()
            val inboxAStarted = CompletableDeferred<Unit>()
            val inboxARelease = CompletableDeferred<JsonObject>()
            transport.inboxSendersHandler = { callIndex, _, _ ->
                if (callIndex == 1) {
                    inboxAStarted.complete(Unit)
                    inboxARelease.await()
                } else {
                    sendersJson("user:reloaded-inbox", "Reloaded Inbox")
                }
            }

            val msgAStarted = CompletableDeferred<Unit>()
            val msgARelease = CompletableDeferred<JsonObject>()
            transport.messagingSendersHandler = { callIndex, _, _, _, _, _ ->
                if (callIndex == 1) {
                    msgAStarted.complete(Unit)
                    msgARelease.await()
                } else {
                    sendersJson("user:reloaded-msg", "Reloaded Msg")
                }
            }

            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            val inboxA = owner.async { repo.inboxSenders("item-inv", version = 3L) }
            inboxAStarted.await()
            repo.invalidateInboxSenders("item-inv")
            inboxARelease.complete(sendersJson("bot:stale-inbox", "Stale Inbox"))
            assertEquals("bot:stale-inbox", inboxA.await()?.defaultSender)

            assertNull(repo.peekInboxSenders("item-inv", version = 3L))
            val inboxFresh = repo.inboxSenders("item-inv", version = 3L)!!
            assertEquals("user:reloaded-inbox", inboxFresh.defaultSender)
            assertEquals(2, transport.inboxSenderCalls.get())

            val msgA = owner.async { repo.messagingSenders("lark", "conv-inv") }
            msgAStarted.await()
            repo.invalidateMessagingSenders("lark", "conv-inv")
            msgARelease.complete(sendersJson("bot:stale-msg", "Stale Msg"))
            assertEquals("bot:stale-msg", msgA.await()?.defaultSender)

            assertNull(repo.peekMessagingSenders("lark", "conv-inv"))
            val msgFresh = repo.messagingSenders("lark", "conv-inv")!!
            assertEquals("user:reloaded-msg", msgFresh.defaultSender)
            assertEquals(2, transport.messagingSenderCalls.get())
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun staleInFlightFailureOrCancellationNeverClearsNewerInFlight() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-inflight-identity-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val transport = RecordingInboxTransport()

            // Part 1: Inbox A fails with 502 while B is in-flight after invalidation.
            val inboxAStarted = CompletableDeferred<Unit>()
            val inboxARelease = CompletableDeferred<JsonObject>()
            val inboxBStarted = CompletableDeferred<Unit>()
            val inboxBRelease = CompletableDeferred<JsonObject>()
            transport.inboxSendersHandler = { callIndex, _, _ ->
                when (callIndex) {
                    1 -> {
                        inboxAStarted.complete(Unit)
                        inboxARelease.await()
                    }
                    2 -> {
                        inboxBStarted.complete(Unit)
                        inboxBRelease.await()
                    }
                    else -> sendersJson("bot:unexpected-third", "Unexpected")
                }
            }

            // Part 2: Messaging A is cancelled while force-refreshed B is in-flight.
            val msgAStarted = CompletableDeferred<Unit>()
            val msgARelease = CompletableDeferred<JsonObject>()
            val msgBStarted = CompletableDeferred<Unit>()
            val msgBRelease = CompletableDeferred<JsonObject>()
            transport.messagingSendersHandler = { callIndex, _, _, _, _, _ ->
                when (callIndex) {
                    1 -> {
                        msgAStarted.complete(Unit)
                        msgARelease.await()
                    }
                    2 -> {
                        msgBStarted.complete(Unit)
                        msgBRelease.await()
                    }
                    else -> sendersJson("bot:unexpected-third", "Unexpected")
                }
            }

            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            val inboxA = owner.async { repo.inboxSenders("item-err", version = 1L) }
            inboxAStarted.await()
            repo.invalidateInboxSenders("item-err")

            val inboxB = owner.async { repo.inboxSenders("item-err", version = 1L) }
            inboxBStarted.await()

            inboxARelease.completeExceptionally(HubFailure(HubError.Server, "stale failure", status = 502))
            val inboxAErr = runCatching { inboxA.await() }.exceptionOrNull()
            assertTrue("Expected stale A failure to surface as HubFailure 502", inboxAErr is HubFailure && inboxAErr.status == 502)

            val inboxC = owner.async { repo.inboxSenders("item-err", version = 1L) }
            repeat(4) { yield() }
            assertEquals("Stale A failure must not clear B's in-flight entry", 2, transport.inboxSenderCalls.get())

            inboxBRelease.complete(sendersJson("user:fresh-b", "Fresh B"))
            assertEquals("user:fresh-b", inboxB.await()?.defaultSender)
            assertEquals("user:fresh-b", inboxC.await()?.defaultSender)
            assertEquals(2, transport.inboxSenderCalls.get())
            assertEquals("user:fresh-b", repo.peekInboxSenders("item-err", version = 1L)?.defaultSender)

            // Part 2: CancellationException must propagate and must not clear newer force-refreshed in-flight.
            val msgA = owner.async { repo.messagingSenders("lark", "conv-cancel") }
            msgAStarted.await()

            val msgB = owner.async { repo.messagingSenders("lark", "conv-cancel", force = true) }
            msgBStarted.await()

            msgARelease.completeExceptionally(CancellationException("stale cancelled"))
            val msgAErr = runCatching { msgA.await() }.exceptionOrNull()
            assertTrue("Expected CancellationException to be rethrown, not swallowed", msgAErr is CancellationException)

            val msgC = owner.async { repo.messagingSenders("lark", "conv-cancel") }
            repeat(4) { yield() }
            assertEquals("Stale A cancellation must not clear B's in-flight entry", 2, transport.messagingSenderCalls.get())

            msgBRelease.complete(sendersJson("user:fresh-msg-b", "Fresh Msg B"))
            assertEquals("user:fresh-msg-b", msgB.await()?.defaultSender)
            assertEquals("user:fresh-msg-b", msgC.await()?.defaultSender)
            assertEquals(2, transport.messagingSenderCalls.get())
            assertEquals("user:fresh-msg-b", repo.peekMessagingSenders("lark", "conv-cancel")?.defaultSender)
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }

    @Test
    fun sameGenerationConcurrentRequestsCoalesceAndTransportSwitchDropsStaleWriteback() = runBlocking {
        val dir = Files.createTempDirectory("inbox-senders-coalesce-switch-test").toFile()
        val owner = CoroutineScope(coroutineContext + SupervisorJob())
        try {
            val transport1 = RecordingInboxTransport()
            val t1Started = CompletableDeferred<Unit>()
            val t1Release = CompletableDeferred<JsonObject>()
            val t1SwitchStarted = CompletableDeferred<Unit>()
            val t1SwitchRelease = CompletableDeferred<JsonObject>()
            transport1.inboxSendersHandler = { callIndex, itemId, _ ->
                if (itemId == "item-coalesce" && callIndex == 1) {
                    t1Started.complete(Unit)
                    t1Release.await()
                } else {
                    t1SwitchStarted.complete(Unit)
                    t1SwitchRelease.await()
                }
            }

            val transport2 = RecordingInboxTransport()
            transport2.inboxSendersHandler = { _, _, _ ->
                sendersJson("user:transport2", "Transport 2")
            }

            val currentTransport = MutableStateFlow<InboxAssistantTransport?>(transport1)
            val conn = object : InboxAssistantConnection {
                override val current: StateFlow<InboxAssistantTransport?> = currentTransport
            }
            val hub = FakeConnection()
            hub.state.value = ConnectionState.Online
            val repo = RealInboxRepository(
                connection = conn,
                journal = InboxReplyJournal(dir.resolve("replies"), "hub/generation"),
                sessions = FakeSessions(),
                interactions = emptyInteractions(),
                scope = owner,
                hubConnection = hub,
                download = { _, _ -> "" },
            )

            // Same-generation concurrent callers coalesce into one network fetch and populate cache.
            val req1 = owner.async { repo.inboxSenders("item-coalesce", version = 1L) }
            t1Started.await()
            val req2 = owner.async { repo.inboxSenders("item-coalesce", version = 1L) }
            val req3 = owner.async { repo.inboxSenders("item-coalesce", version = 1L) }
            repeat(4) { yield() }
            assertEquals(1, transport1.inboxSenderCalls.get())

            t1Release.complete(sendersJson("user:coalesced", "Coalesced"))
            assertEquals("user:coalesced", req1.await()?.defaultSender)
            assertEquals("user:coalesced", req2.await()?.defaultSender)
            assertEquals("user:coalesced", req3.await()?.defaultSender)
            assertEquals("user:coalesced", repo.inboxSenders("item-coalesce", version = 1L)?.defaultSender)
            assertEquals(1, transport1.inboxSenderCalls.get())

            // Transport/credential switch invalidates cache and blocks stale writeback even with identical scope.
            val staleOnT1 = owner.async { repo.inboxSenders("item-switch", version = 1L) }
            t1SwitchStarted.await()
            currentTransport.value = transport2
            repeat(4) { yield() }
            assertNull(repo.peekInboxSenders("item-coalesce", version = 1L))

            t1SwitchRelease.complete(sendersJson("bot:stale-t1", "Stale T1"))
            assertEquals("bot:stale-t1", staleOnT1.await()?.defaultSender)
            assertNull(repo.peekInboxSenders("item-switch", version = 1L))

            val freshOnT2 = repo.inboxSenders("item-switch", version = 1L)!!
            assertEquals("user:transport2", freshOnT2.defaultSender)
            assertEquals(1, transport2.inboxSenderCalls.get())
        } finally {
            owner.coroutineContext[Job]!!.cancelAndJoin()
            dir.deleteRecursively()
        }
    }
}
