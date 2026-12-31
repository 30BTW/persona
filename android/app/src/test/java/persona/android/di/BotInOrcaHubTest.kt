package persona.android.di

import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.NetworkInfo
import android.os.Looper
import androidx.arch.core.executor.ArchTaskExecutor
import androidx.arch.core.executor.TaskExecutor
import androidx.test.core.app.ApplicationProvider
import java.security.Security
import java.time.Instant
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowNetworkCapabilities
import org.robolectric.shadows.ShadowNetworkInfo
import persona.android.PersonaApp
import persona.core.contracts.BotInOrcaException
import persona.core.contracts.BotRef
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.OrcaOnly
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.inOrcaOnly
import persona.core.contracts.isInOrcaOnly
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.data.StoredScope
import persona.core.data.addPairedHub
import persona.core.domain.answer.rowLine
import persona.core.domain.sort.AgentQuery
import persona.core.domain.sort.admits
import persona.core.domain.sort.waitsForYou

/**
 * A bot that is handled in Orca only (#51008), through the app's own runtime, HTTP, socket, queue and merged lists. Two made-up
 * hubs answer on this machine, each with a computer, a bot, a chat and a card of the very same ids. One of the bots is blocked.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class, shadows = [ShadowConnectionRuntimePersonaApp::class])
class BotInOrcaHubTest {
    private val app: PersonaApp = ApplicationProvider.getApplicationContext()
    private var runtime: ConnectionRuntime? = null

    @Before fun setUpRuntime() {
        Security.addProvider(FakeAndroidKeyStoreProvider())
        ArchTaskExecutor.getInstance().setDelegate(object : TaskExecutor() {
            override fun executeOnDiskIO(runnable: Runnable) = runnable.run()
            override fun executeOnMainThread(runnable: Runnable) = runnable.run()
            override fun postToMainThread(runnable: Runnable) = runnable.run()
            override fun isMainThread() = Thread.currentThread() === Looper.getMainLooper().thread
        })
        val network = app.getSystemService(ConnectivityManager::class.java)
        shadowOf(network).setActiveNetworkInfo(ShadowNetworkInfo.newInstance(
            NetworkInfo.DetailedState.CONNECTED, ConnectivityManager.TYPE_WIFI, 0, true, NetworkInfo.State.CONNECTED))
        val capabilities = ShadowNetworkCapabilities.newInstance()
        shadowOf(capabilities).addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
        shadowOf(network).setNetworkCapabilities(network.activeNetwork, capabilities)
    }

    private fun closeRuntimeOnly() {
        runtime?.groups?.value?.forEach { it.close() }
        runtime?.let { runBlocking { it.dataStore.close() } }
        runtime = null
    }

    @After fun closeRuntime() {
        closeRuntimeOnly()
        ArchTaskExecutor.getInstance().setDelegate(null)
        Security.removeProvider("AndroidKeyStore")
        app.scope.cancel()
    }

    /** [far]: the bot has a second chat, which is on no loaded page of the list; its own row never says that the bot is blocked. */
    private class Hub(val id: String, val far: Boolean) : AutoCloseable {
        /** The rule is set on the bot's computer; what the hub pushes of it, the test says. */
        @Volatile var blocked = false
        /** What the row says of it, which may come first or last. */
        @Volatile var marked: Boolean? = null
        /** Whether the card is put up: not again by a hub or a computer that has started anew meanwhile. */
        @Volatile var asks = true
        /** The user took the bot off the list: its row is there by its id alone. */
        @Volatile var off = false
        /** The hub sends no content for a card while its bot is blocked; one before #51007 does. */
        @Volatile var bare = false
        /** Reading the chat fails for a reason of its own. */
        @Volatile var broken = false
        val asked = CopyOnWriteArrayList<String>()
        private val sockets = CopyOnWriteArrayList<WebSocket>()
        private val bot get() = """{"id":"b-1","name":"Helper","home":true${if (blocked) ""","blocked":true""" else ""}}"""
        val session get() = row("Newest")
        /** The chat in the list with a [word] in every place that a list, a search or a line under it could show. */
        fun row(word: String) = """{"machine_id":"studio","session_id":"home","title":"$word title","status":"idle","state":"unread","last_text":"$word words","asks":"$word ask",
            "failure_reason":"$word failure","turn_error":"$word error","start_error":"$word start","activity":"$word step","pending_interactions":1,"updated_at":"2030-01-01T00:00:00Z",
            "work":{"phase":"blocked","on":"user","needs_you":1,"line":"$word line","closeout":{"summary":"$word closeout"}},"undelivered":[{"id":"u-1","text":"$word held"}],"bot":$bot}"""
        val card get() = """{"id":"ix-1","machine_id":"studio","session_id":"home","kind":"question","created_at":"2030-01-01T00:00:00Z"${if (blocked && bare) "" else ""","summary":"Which color?",
            "questions":[{"question":"Which color?","options":[{"label":"Blue"}]}]"""}${if (blocked) ""","terminal_only":true,"answer_in":"orca"""" else ""},"bot":$bot}"""
        private val row get() = (marked ?: blocked).let { blocked -> """{"id":"bot_a:endpoint","title":"Helper","rankTimeMs":5,${if (blocked) "" else """"previewText":"Newest words","""}"bot":{"botId":"b-1","machineId":"studio",
            "status":"needs_you","needsYou":1${if (far && !blocked) ""","chatsAvailable":true""" else ""}${if (blocked) ""","blocked":true,"waiting":[{"id":"q1","terminalOnly":true}]""" else ""","sessionId":"home","waiting":[{"id":"q1","sessionId":"home","ask":"Which color?"}]"""}}}""" }
        fun restart() = sockets.toList().forEach { sockets -= it; it.close(1001, "restarting") }
        fun push(frame: String) = sockets.forEach { it.send(frame.replace("\n", "")) }
        private fun json(body: String) = MockResponse().setHeader("Content-Type", "application/json").setBody(body)
        private val refusal get() = json("""{"error":"This Bot is handled in Orca only.","code":"bot_blocked","retryable":false,"delivered":"none"}""").setResponseCode(403)
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse {
                    val path = request.requestUrl!!.encodedPath
                    if ("/sessions/studio/" in path || "/interactions" in path) asked += "${request.method} $path"
                    if (far && request.requestUrl!!.queryParameter("session_id") == "far")
                        return json("""{"sessions":[{"machine_id":"studio","session_id":"far","title":"Handover list","status":"idle","state":"idle","bot":{"id":"b-1","name":"Helper"}}]}""")
                    return when (path) {
                        "/api/v1/health" -> json("""{"ok":true,"hub_id":"$id"}""")
                        "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                sockets += webSocket
                                webSocket.send("""{"type":"hello","hub_id":"$id","features":["client_ops","sessions_lookup"],"endpoints":[]}""")
                            }
                            override fun onMessage(webSocket: WebSocket, text: String) {
                                if (blocked && "\"subscribe\"" in text && "\"home\"" in text) webSocket.send("""{"type":"error","machine_id":"studio","session_id":"home","backlog":true,""" +
                                    """"incomplete":true,"code":"bot_blocked","retryable":false,"delivered":"none","error":"This Bot is handled in Orca only."}""")
                            }
                        })
                        "/api/v1/machines" -> json("""{"machines":[{"id":"studio","name":"Studio","online":true}]}""")
                        "/api/v1/sessions" -> json("""{"sessions":[${if (blocked) "" else session}]}""")
                        "/api/v1/interactions" -> json("""{"interactions":[${if (asks) card else ""}]}""")
                        "/api/v1/agents/sessions" -> json("""{"sessions":[${if (off) "" else row}]}""")
                        "/api/v1/agents/sessions/bot_a:endpoint" -> json("""{"session":$row}""")
                        "/api/v1/sessions/studio/home/items" -> if (broken) MockResponse().setResponseCode(503) else if (blocked) refusal else json("""{"items":[{"id":"i-1","kind":"text","role":"assistant","text":"The plan is ready.","seq":1}],"has_more":false}""")
                        "/api/v1/agents/sessions/bot_a:endpoint/chats" -> if (blocked) refusal else json("""{"machineId":"studio","botId":"b-1","chats":[{"chatId":"c-1","sessionId":"far"}]}""")
                        "/api/v1/sessions/studio/far/messages", "/api/v1/sessions/studio/home/messages" -> if (blocked) refusal else json("""{"ok":true,"delivered":"yes"}""")
                        "/api/v1/interactions/ix-1/resolve" -> if (blocked) refusal else json("{}")
                        else -> MockResponse().setResponseCode(404)
                    }
                }
            }
            start()
        }
        fun posted(tail: String) = asked.count { it == "POST /api/v1/$tail" }
        /** How often it was asked, once nothing is under way any more: what was sent before the phone knew may arrive after. */
        suspend fun quiet(): Int { while (true) { val before = asked.size; delay(300); if (asked.size == before) return before } }
        override fun close() = server.shutdown()
    }

    private suspend fun until(what: String, holds: suspend () -> Boolean) = try { withTimeout(15_000) { while (!holds()) delay(20) } }
        catch (_: kotlinx.coroutines.TimeoutCancellationException) { throw AssertionError("Not reached: $what") }

    /** Both hubs as the app has them once it is connected, the cards and rows read and the chat of the second hub's bot open. */
    private class Phone(val home: Hub, val work: Hub, val runtime: ConnectionRuntime, val stacks: GroupStacks, val interactions: InteractionCenter, val bots: AgentBots, val seen: List<String>) {
        val mine = SessionKey("studio", "home")
        val theirs = SessionKey("studio~$WORK", "home")
        val held = OrcaOnly(setOf(BotRef(theirs.machineId, "b-1")), setOf(theirs))
        fun card(key: SessionKey) = interactions.pending.value.firstOrNull { it.sessionKey == key }
        fun message(id: String) = runtime.messages.outbox.value.firstOrNull { it.clientMessageId == id }
        suspend fun row() = bots.bots.first().single { it.machineId == theirs.machineId }
    }

    private fun phone(far: Boolean = false, block: suspend Phone.() -> Unit) = runBlocking {
        Hub("home-hub", far).use { home -> Hub("work-hub", far).use { work ->
            val parent = CoroutineScope(SupervisorJob() + Dispatchers.IO)
            val store = HubDataStore(app, parent) { _, _ -> error("The fixture only writes pairing data") }
            try {
                for ((at, hub) in listOf(home to "g00000001", work to WORK).withIndex()) {
                    val scope = store.storeHub(HubCredentials(hub.first.server.url("/").toString(), hub.first.id, null, emptyList(), "test-token", deviceId = "device-${hub.first.id}"))
                    store.change { it.addPairedHub(StoredScope.of(scope), null, at + 1L) { hub.second } }
                }
            } finally { store.close(); parent.cancel() }
            val runtime = ConnectionRuntime(app).also { this@BotInOrcaHubTest.runtime = it }
            val stacks = GroupStacks(app, runtime, StoredTranslationSettings(app.getSharedPreferences("bot-in-orca-test", 0)))
            runtime.start()
            runtime.settled()
            val pages = CoroutineScope(SupervisorJob() + Dispatchers.IO)
            try {
                withContext(Dispatchers.IO) {
                    until("both hubs' services") { stacks.stacks.value.size == 2 }
                    val seen = CopyOnWriteArrayList<String>()
                    val phone = Phone(home, work, runtime, stacks, mergedInteractions(stacks),
                        requireNotNull(mergedAgentBots(stacks.stacks.value.mapNotNull { it.agentBots?.inGroup(it.names) })), seen)
                    pages.launch { phone.bots.follow() }
                    val chat = stacks.of(phone.theirs.machineId)!!.repositories.chats
                    pages.launch { chat.observe(GroupKeys.rawKey(phone.theirs)).collect { seen += it.items.joinToString { item -> item.text.orEmpty() } } }
                    until("both cards and rows") { phone.card(phone.mine)?.summary != null && phone.card(phone.theirs)?.summary != null && phone.bots.bots.first().count { it.sessionId == "home" } == 2 }
                    until("the open chat") { seen.lastOrNull() == "The plan is ready." }
                    phone.block()
                }
            } finally { pages.cancel() }
        } }
    }

    @Test fun aBlockHoldsOnItsHubAloneFromTheFirstWordUntilTheHubOffersTheChatAgain() = phone {
        // The rule is set. Nothing is pushed yet: the first request the hub refuses says it for all of the bot.
        work.blocked = true
        runtime.messages.send(theirs, "Is it done?", "m-1")
        until("the block") { bots.orcaOnly.first().bots == setOf(BotRef("studio~$WORK", "b-1")) }
        until("a first try is over, with its words") { message("m-1")?.let { it.state == DeliveryState.Refused && it.text == "Is it done?" } == true }
        until("the card is to read only") { card(theirs)?.isInOrcaOnly == true }
        until("the open chat shows nothing") { seen.last() == "" }
        assertFalse(interactions.pending.value.first { it.sessionKey == theirs }.toString().contains("Which color?"))
        assertEquals("the other hub's of the same ids is as it was", "Which color?", card(mine)?.summary)
        until("one row of two") { bots.bots.first().map { it.blocked to it.needsYou } == listOf(false to 1, true to 1) }

        val before = work.quiet()
        // Another request of the open page may have been refused before the message went.
        val tries = work.posted("sessions/studio/home/messages")
        assertTrue("$tries", tries <= 1)
        val answer = Resolution(answers = mapOf("Which color?" to "Blue"))
        assertTrue(runCatching { interactions.resolve("ix-1~$WORK", answer) }.exceptionOrNull() is BotInOrcaException)
        runtime.messages.send(theirs, "One more thing", "m-2")
        until("held back here") { message("m-2")?.state == DeliveryState.Refused }
        assertFalse(runtime.messages.retry("m-1"))
        work.push("""{"type":"revs","machine_id":"studio","revs":{"home":9}}""")
        delay(300)
        assertEquals("nothing more is asked of it", before, work.asked.size)
        interactions.resolve("ix-1", answer)
        assertEquals(1 to 0, home.posted("interactions/ix-1/resolve") to work.posted("interactions/ix-1/resolve"))
        runtime.messages.send(mine, "To the other one", "m-3")
        until("the other hub's bot is written to") { home.posted("sessions/studio/home/messages") == 1 }

        // As the hub tells it: the chat leaves the list. Then the rule is lifted, the row first and the chat after it.
        work.push("""{"type":"sessions","machine_id":"studio","sessions":[]}""")
        work.push("""{"type":"interaction","interaction":${work.card}}""")
        until("it has left the list") { stacks.of(theirs.machineId)!!.repositories.sessions.sessions.value.isEmpty() }
        work.blocked = false
        work.push("""{"type":"interaction","interaction":${work.card}}""")
        until("the card opens by its own word") { card(theirs)?.summary == "Which color?" }
        work.push("""{"type":"sessions","machine_id":"studio","sessions":[${work.session}]}""")
        until("the chat is offered again") { bots.orcaOnly.first().isEmpty }
        until("and opens where it was") { seen.last() == "The plan is ready." }
        delay(300)
        assertEquals("nothing goes by itself", tries, work.posted("sessions/studio/home/messages"))
        assertTrue(runtime.messages.retry("m-1"))
        until("the user sends it") { work.posted("sessions/studio/home/messages") == tries + 1 }
        assertEquals(DeliveryState.Refused, message("m-2")?.state)
    }

    /** The subscription gets no word of its own. The page follows the bots' rows; that the chat falls silent or fails to load says nothing. */
    @Test fun anOpenPageHearsOfItByTheBotsRowAndNotBySilence() = phone {
        work.broken = true
        work.push("""{"type":"revs","machine_id":"studio","revs":{"home":9}}""")
        until("a read that fails") { work.asked.count { it.endsWith("/items") } > 1 }
        delay(300)
        assertTrue(bots.orcaOnly.first().isEmpty)
        assertEquals("The plan is ready.", seen.last())
        work.blocked = true
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("the block") { bots.orcaOnly.first() == held }
        until("the open chat shows nothing") { seen.last() == "" }
        until("nor does the card") { card(theirs)?.isInOrcaOnly == true }
        assertEquals("Which color?", card(mine)?.summary)
        val before = work.quiet()
        work.push("""{"type":"revs","machine_id":"studio","revs":{"home":10}}""")
        delay(300)
        assertEquals("without asking for the chat once more", before, work.asked.size)
    }

    /**
     * As a real hub tells it of a chat that is on no loaded page and has no card (#51041): the open subscription falls silent, the
     * chat's own row comes without the mark, and the bot's row alone has it. Refused meanwhile, the chat still opens again after the block.
     */
    @Test fun aChatOnNoLoadedPageClosesByTheBotsRowAndIsBackAfterTheBlock() = phone(far = true) {
        val far = SessionKey(theirs.machineId, "far")
        val helper = SessionBot("b-1", "Helper")
        suspend fun held(chat: SessionKey) = bots.orcaOnly.first().holds(chat, helper)
        work.blocked = true
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("its page closes") { held(far) }
        assertFalse("the other hub's chat of the same ids", held(SessionKey(mine.machineId, "far")))
        // The reply in a notification from before the block. Only the hub's refusal tells this phone of the chat, and not whose it is.
        runtime.messages.send(far, "Hand it over", "m-far")
        until("it is refused") { message("m-far")?.state == DeliveryState.Refused }
        until("the chat is known") { far in bots.orcaOnly.first().chats }
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        delay(1_500)
        assertTrue("its own row frees nothing", held(far))
        work.blocked = false
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("it opens again") { !held(far) }
        delay(300)
        assertEquals("nothing goes by itself", 1, work.posted("sessions/studio/far/messages"))
        assertEquals("Hand it over" to DeliveryState.Refused, message("m-far")?.let { it.text to it.state })
        assertEquals(0, home.posted("sessions/studio/far/messages"))

        // The same once the user has taken the bot off the list: the event names a row that the list does not have.
        work.off = true
        work.push("""{"type":"agents.prefs"}""")
        until("it is off the list") { bots.bots.first().none { it.machineId == far.machineId } }
        assertFalse(held(far))
        work.blocked = true
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("its page closes") { held(far) }
        assertFalse("the other hub's chat of the same ids", held(SessionKey(mine.machineId, "far")))
        work.blocked = false
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("it opens again") { !held(far) }
    }

    /** A chat opened from a link gets the frame of a failed backlog with the code, before any row says so. */
    @Test fun aNewSubscriptionIsToldByTheOrdinaryErrorFrame() = phone {
        work.marked = false
        work.broken = true
        work.blocked = true
        work.restart()
        until("the chat is held, by the frame alone") { bots.orcaOnly.first() == OrcaOnly(chats = setOf(theirs)) }
        until("the open chat shows nothing") { seen.last() == "" }
        assertEquals("the other hub's is another chat", "Which color?", card(mine)?.summary)
    }

    /** The folder of one side chat is blocked, not the bot's. Its card says so, and the bot's other chats go on: read, listed and written to. */
    @Test fun aWordAboutOneChatLeavesTheBotsOthersAlone() = phone(far = true) {
        val far = SessionKey(theirs.machineId, "far")
        val words = CopyOnWriteArrayList<String>()
        val watching = CoroutineScope(Dispatchers.IO).launch { bots.orcaOnly.collect { if (it.holds(theirs, SessionBot("b-1", "Helper"))) words += "$it" } }
        try {
            work.push("""{"type":"interaction","interaction":{"id":"ix-2","machine_id":"studio","session_id":"far","kind":"question","created_at":"2030-01-01T00:00:00Z","terminal_only":true,
                "answer_in":"orca","questions":[{"question":"Answer it in Orca.","options":[]}],"bot":{"id":"b-1","name":"Helper","blocked":true}}}""")
            until("that chat is held") { bots.orcaOnly.first() == OrcaOnly(chats = setOf(far)) }
            until("its card is there to read") { card(far)?.isInOrcaOnly == true }
            work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
            runtime.messages.send(theirs, "Go on", "m-1")
            until("the main chat takes a message") { work.posted("sessions/studio/home/messages") == 1 }
            delay(1_200)
            assertEquals("its main chat was never held", emptyList<String>(), words)
            assertEquals("The plan is ready.", seen.last())
            assertEquals(false to "home", row().let { it.blocked to it.sessionId })
            assertEquals(OrcaOnly(chats = setOf(far)), bots.orcaOnly.first())
            // The rule is lifted: the list of sessions has changed, and the hub has the chat's row.
            work.push("""{"type":"sessions_list","revision":"r-2"}""")
            until("it is offered again") { bots.orcaOnly.first().isEmpty }
        } finally { watching.cancel() }
    }

    /** The app starts again while its hubs are away. What it kept of the held chat stays on the disk; of the other hub's it is shown. */
    @Test fun aStartShowsNoWordOfWhatIsHeld() {
        phone {
            // The other hub's chat is read as well, so that the phone keeps both.
            withTimeout(15_000) { stacks.of(mine.machineId)!!.repositories.chats.observe(mine).first { chat -> chat.items.any { it.text == "The plan is ready." } } }
            delay(1_000)
            work.blocked = true
            work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
            until("the block") { bots.orcaOnly.first() == held }
            until("the card is to read only") { card(theirs)?.isInOrcaOnly == true }
            until("it is kept") { stacks.of(theirs.machineId)!!.repositories.snapshots.read("bots-in-orca").orEmpty().contains("home") }
        }
        repeat(5) { start ->
            closeRuntimeOnly()
            val again = ConnectionRuntime(app).also { runtime = it }
            val stacks = GroupStacks(app, again, StoredTranslationSettings(app.getSharedPreferences("bot-in-orca-test", 0)))
            val seen = CopyOnWriteArrayList<Pair<Boolean, String>>()
            val watching = CoroutineScope(SupervisorJob() + Dispatchers.IO)
            fun watch(stack: GroupStack) {
                val theirs = stack.names.namespace != null
                watching.launch(Dispatchers.Unconfined) { stack.repositories.shownSessions.collect { rows -> rows.forEach { seen += theirs to it.toString() } } }
                watching.launch(Dispatchers.Unconfined) { stack.repositories.chats.observe(SessionKey("studio", "home")).collect { chat -> chat.items.forEach { seen += theirs to it.text.orEmpty() } } }
                watching.launch(Dispatchers.Unconfined) { stack.repositories.interactions.pending.collect { cards -> cards.forEach { seen += theirs to it.toString() } } }
                watching.launch(Dispatchers.Unconfined) { stack.agentBots!!.bots.collect { rows -> rows.forEach { seen += theirs to it.toString() } } }
            }
            try {
                val known = HashSet<GroupStack>()
                watching.launch(Dispatchers.Unconfined) { stacks.stacks.collect { list -> list.filter(known::add).forEach(::watch) } }
                again.start()
                runBlocking {
                    again.settled()
                    until("start $start: both hubs") { known.size == 2 }
                    until("start $start: the other hub's chat, row and card as they were kept") {
                        listOf("Newest words", "The plan is ready.", "Which color?").all { word -> seen.any { !it.first && word in it.second } }
                    }
                    delay(200)
                }
                val words = Regex("Newest|The plan is ready|Which color")
                assertEquals("start $start", emptyList<String>(), seen.filter { it.first && words.containsMatchIn(it.second) }.map { it.second.take(200) })
                assertTrue("its row and card are there", seen.any { it.first && "Helper" in it.second })
            } finally { watching.cancel() }
        }
    }

    /** Only that the bot waits and how much is left of a card, in the place of the one that is there, over a lost connection too. */
    @Test fun aCardWithoutItsContentTakesThePlaceOfTheOneThatIsThere() = phone {
        val before = interactions.pending.value
        val open = card(theirs)!!
        val seen = CopyOnWriteArrayList<List<Interaction>>()
        val watching = CoroutineScope(Dispatchers.IO).launch { interactions.pending.collect(seen::add) }
        try {
            work.bare = true
            work.blocked = true
            work.push("""{"type":"interaction","interaction":${work.card}}""")
            until("it is to read only") { card(theirs) == open.inOrcaOnly() }
            work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
            until("its row says it as well") { row().blocked }
            assertEquals("each where it was", before.map { it.id to it.createdAt }, interactions.pending.value.map { it.id to it.createdAt })
            val from = seen.size
            work.restart()
            until("it is asked for again") { work.asked.count { it == "GET /api/v1/interactions" } > 1 }
            until("both are there") { card(theirs) != null && card(mine) != null }
            delay(300)
            // One that an older hub, or an answer that is late, still sends with everything in it.
            work.bare = false
            work.push("""{"type":"interaction","interaction":${work.card}}""")
            delay(300)
            assertEquals(open.inOrcaOnly(), card(theirs))
            assertFalse("no word of it in between", seen.drop(from).flatten().any { it.sessionKey == theirs && "Which color?" in it.toString() })
            assertTrue("never twice", seen.all { list -> list.count { it.sessionKey == theirs } <= 1 })
            assertEquals("it counts as it did", 1 to true, row().let { it.needsYou to it.waitsForYou })
            val scope = stacks.of(theirs.machineId)!!.data.scope.path
            until("nor on the disk") { app.noBackupFilesDir.walk().filter { it.isFile && scope in it.path }.none { "Which color?" in it.readText() } }
            assertEquals("Which color?", card(mine)?.summary)
            work.blocked = false
            work.push("""{"type":"interaction","interaction":${work.card}}""")
            work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
            until("the same card, open") { card(theirs) == open }
            delay(200)
            assertEquals("nobody answered it", 0, work.posted("interactions/ix-1/resolve"))
        } finally { watching.cancel() }
    }

    // The chat stays in the list, since a refusal, a card, a frame or the bot's row are often first. Whichever says it, no list and no
    // search has a word of it from then on; after the block the hub's present row counts, not the one from before.

    @Test fun aRowLosesItsWordsByARefusal() = rowLosesItsWords { runtime.messages.send(theirs, "Is it done?", "m-1") }
    @Test fun aRowLosesItsWordsByItsCard() = rowLosesItsWords { work.push("""{"type":"interaction","interaction":${work.card}}""") }
    @Test fun aRowLosesItsWordsByItsBotsRow() = rowLosesItsWords { work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""") }
    @Test fun aRowLosesItsWordsByItsOwnMark() = rowLosesItsWords { work.push("""{"type":"sessions","machine_id":"studio","sessions":[${work.row("Middle")}]}""") }
    @Test fun aRowLosesItsWordsByARefusedSubscription() = rowLosesItsWords {
        work.push("""{"type":"error","machine_id":"studio","session_id":"home","backlog":true,"incomplete":true,"code":"bot_blocked","retryable":false,"delivered":"none","error":"Blocked"}""")
    }

    private fun rowLosesItsWords(say: suspend Phone.() -> Unit) = phone {
        val list = mergedSessions(stacks)
        fun row(key: SessionKey) = list.sessions.value.firstOrNull { it.key == key }
        fun words(of: Session?) = of.toString().contains(Regex("Newest|Middle"))
        until("both rows") { words(row(mine)) && words(row(theirs)) }
        val twin = row(mine)
        val seen = CopyOnWriteArrayList<Session>()
        val watching = CoroutineScope(Dispatchers.IO).launch { list.sessions.collect { rows -> rows.firstOrNull { it.key == theirs }?.let(seen::add) } }
        try {
            work.blocked = true
            say()
            until("the row is without words") { row(theirs)?.bot?.blocked == true }
            val shown = row(theirs)!!
            assertFalse("$shown", words(shown))
            assertEquals("Helper", shown.displayTitle)
            assertFalse("a search", AgentQuery.parse("Newest").admits(shown, false, null, Instant.now()))
            assertEquals("no line under it", null, shown.rowLine(null, Instant.now()))
            assertEquals("its counts and state", listOf("unread", 1, 1), listOf(shown.state, shown.pendingInteractions, shown.work?.needsYou))
            assertEquals("the other hub's", twin, row(mine))
            until("whoever looks has seen that") { seen.lastOrNull()?.bot?.blocked == true }
            val from = seen.size
            work.push("""{"type":"sessions","machine_id":"studio","sessions":[${work.row("Middle")}]}""")
            until("it is brought up to date") { stacks.of(theirs.machineId)!!.repositories.sessions.sessions.value.single().bot?.blocked == true }
            work.blocked = false
            work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
            work.push("""{"type":"sessions","machine_id":"studio","sessions":[${work.row("After")}]}""")
            until("the hub's present row") { row(theirs)?.lastText == "After words" }
            delay(100)
            assertFalse("nothing from before in between", seen.drop(from).any(::words))
        } finally { watching.cancel() }
    }

    /** The hub starts again while the bot is blocked and does not put the card up any more. */
    @Test fun aCardThatIsNotPutUpAgainStaysAwayAndTheRowStillCountsIt() = phone {
        work.blocked = true
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        until("the card is to read only") { card(theirs)?.isInOrcaOnly == true }
        work.asks = false
        work.restart()
        until("the new list is read") { card(theirs) == null }
        assertEquals("Which color?", card(mine)?.summary)
        row().let { assertEquals(listOf(1, true, true), listOf(it.needsYou, it.waitsForYou, it.waiting.single().terminalOnly)) }
        assertTrue("what is left of it on the phone is told where it is answered", interactions.isInOrcaOnly(theirs))
        assertFalse(interactions.isInOrcaOnly(mine))
        work.blocked = false
        work.push("""{"type":"agents","session_ids":["bot_a:endpoint"]}""")
        work.push("""{"type":"sessions","machine_id":"studio","sessions":[${work.session}]}""")
        until("free again") { bots.orcaOnly.first().isEmpty }
        delay(500)
        assertEquals("nor by the lift", null, card(theirs))
        assertEquals(0, work.posted("interactions/ix-1/resolve"))
    }

    private companion object { const val WORK = "g0a1b2c3d" }
}
