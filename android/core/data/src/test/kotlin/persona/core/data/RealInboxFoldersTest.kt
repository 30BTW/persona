package persona.core.data

import java.io.File
import java.nio.file.Files
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.CoreText
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolderSettingsPatch
import persona.core.contracts.InboxFolderState
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.api.InboxAssistantConnection
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SessionsRepository
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import kotlin.coroutines.coroutineContext

@OptIn(ExperimentalCoroutinesApi::class)
class RealInboxFoldersTest {
    private fun newRepo(transport: InboxAssistantTransport, scope: TestScope, rows: List<persona.core.contracts.Session> = emptyList(),
        cards: MutableStateFlow<List<persona.core.contracts.Interaction>> = MutableStateFlow(emptyList())): RealInboxRepository {
        val dir = Files.createTempDirectory("inbox-folders-test").toFile()
        val connection = object : InboxAssistantConnection {
            override val current: StateFlow<InboxAssistantTransport?> = MutableStateFlow(transport)
        }
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow(emptyList<persona.core.contracts.Machine>())
            override val sessions = MutableStateFlow(rows)
            override suspend fun refresh() = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = cards
            override val arrivals = kotlinx.coroutines.flow.emptyFlow<persona.core.contracts.Interaction>()
            override val lostAnswers = kotlinx.coroutines.flow.emptyFlow<Unit>()
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: persona.core.contracts.Resolution) = Unit
        }
        return RealInboxRepository(
            connection = connection,
            journal = InboxReplyJournal(dir, "hub1/gen1"),
            sessions = sessions,
            interactions = interactions,
            scope = scope.backgroundScope,
            download = { _, _ -> "" },
        )
    }

    /** Whose chat asks, the listed session says best. What it is called is the card's to say, whatever name the list has for it. */
    @Test fun aBotsCardIsCalledWhatTheHubPutsOnIt() = runTest {
        val home = SessionBot("b-1", "Helper", home = true)
        val side = SessionBot("b-1", "Helper")
        val closed = Session("studio", "old", status = "offline", bot = side.copy(untitled = true))
        val sent = Interaction("q1", machineId = "studio", sessionId = "old", sessionTitle = "Helper", kind = "question", bot = home)
        val rows = listOf(closed, Session("studio", "named", title = "Trip", bot = side), Session("studio", "work", title = "Fix login"),
            // The same bot id and session on another computer is another bot's chat.
            Session("laptop", "named", title = "Paint", bot = side))
        val named = sent.copy(sessionId = "named", bot = side)
        val cards = MutableStateFlow(listOf(sent, named.copy(id = "kept back", sessionTitle = null), named.copy(id = "generic", sessionTitle = "Persona", bot = null),
            named.copy(id = "allowed", sessionTitle = "Trip"), named.copy(id = "elsewhere", machineId = "laptop", sessionTitle = "Paint"),
            named.copy(id = "not listed", sessionId = "gone", sessionTitle = "Sketch"), sent.copy(id = "ordinary", sessionId = "work", sessionTitle = null, bot = null)))
        val repo = newRepo(FakeTransport(), this, rows, cards)
        fun shown() = repo.snapshot.value.interactions.associate { it.id to it.sessionTitle }
        runCurrent()
        val before = mapOf("q1" to CoreText.of(CoreText.Key.BotChatEarlier).shown, "kept back" to "", "generic" to "", "allowed" to "Trip",
            "elsewhere" to "Paint", "not listed" to "Sketch", "ordinary" to "Fix login")
        assertEquals(before, shown())
        assertEquals("whose they are is said all the same", setOf("Helper"), repo.snapshot.value.interactions.filter { it.id != "ordinary" }.mapTo(HashSet()) { it.bot?.name })
        // The same card again, its title taken back: a like-named chat on another computer keeps its own.
        cards.value = cards.value.map { if (it.id == "allowed") it.copy(sessionTitle = null) else it }
        runCurrent()
        assertEquals(before + ("allowed" to ""), shown())
    }

    private class FakeTransport : InboxAssistantTransport {
        override val scope = "hub1/gen1"
        var listJson = """{"items":[
            {"id":"i1","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"Alert","preview":"CI","count":1,"folder":"work/alerts","folder_by":"model"},
            {"id":"i2","source":"mail","account":"m1","account_name":"Mail","kind":"mail","title":"Legacy","preview":"Hi","count":1,"manager":"mgr-2"}
        ]}"""
        var foldersHandler: suspend () -> JsonObject = {
            JsonCodec.parseToJsonElement("""{"enabled":true,"rules":"Alerts to work/alerts","folders":[{"path":"work/alerts","count":1,"open":1}]}""").jsonObject
        }
        var updateHandler: suspend (InboxFolderSettingsPatch) -> JsonObject = { patch ->
            JsonCodec.parseToJsonElement("""{"enabled":${patch.enabled ?: false},"rules":"${patch.rules.orEmpty()}","folders":[]}""").jsonObject
        }
        val moveCalls = mutableListOf<Triple<String, InboxFolderMove, String?>>()
        var moveResponse: (String, InboxFolderMove) -> JsonObject = { id, move ->
            when (move) {
                is InboxFolderMove.Set -> JsonCodec.parseToJsonElement(
                    """{"id":"$id","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"Alert","preview":"CI","count":1,"folder":"${move.path}","folder_by":"user"}""",
                ).jsonObject
                InboxFolderMove.Unfiled -> JsonCodec.parseToJsonElement(
                    """{"id":"$id","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"Alert","preview":"CI","count":1,"folder_by":"user"}""",
                ).jsonObject
                InboxFolderMove.LetAiDecide -> JsonCodec.parseToJsonElement(
                    """{"id":"$id","source":"lark","account":"feishu","account_name":"Lark","kind":"dm","title":"Alert","preview":"CI","count":1}""",
                ).jsonObject
            }
        }

        override suspend fun inbox(): JsonObject = JsonCodec.parseToJsonElement(listJson).jsonObject
        override suspend fun setDone(itemId: String, done: Boolean) = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String) = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?) = JsonObject(emptyMap())
        override suspend fun assistant() = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean) = JsonObject(emptyMap())
        override suspend fun pins() = JsonObject(emptyMap())
        override suspend fun mutes() = JsonObject(emptyMap())
        override suspend fun media(ref: String) = ByteArray(0)

        override suspend fun inboxFolders(sources: String?): JsonObject = foldersHandler()
        override suspend fun updateInboxFolders(patch: InboxFolderSettingsPatch, sources: String?): JsonObject = updateHandler(patch)
        override suspend fun moveInboxItemFolder(itemId: String, move: InboxFolderMove): JsonObject {
            moveCalls += Triple(itemId, move, coroutineContext[RequestManager]?.id)
            return moveResponse(itemId, move)
        }
    }

    @Test fun decodesFolderFieldsAndReconcilesMovesWithManagerRouting() = runTest(StandardTestDispatcher()) {
        val transport = FakeTransport()
        val repo = newRepo(transport, this)
        repo.refresh()

        val first = repo.snapshot.value.records.first { it.hubItemId == "i1" }
        assertEquals("work/alerts", first.item.folder)
        assertEquals(InboxFolderBy.MODEL, first.item.folderBy)

        val second = repo.snapshot.value.records.first { it.hubItemId == "i2" }
        assertNull(second.item.folder)
        assertNull(second.item.folderBy)
        assertEquals("mgr-2", second.manager)

        // Move to custom path
        val moved = repo.moveInboxItemFolder(second, InboxFolderMove.Set("projects/alpha"))
        assertEquals("projects/alpha", moved.item.folder)
        assertEquals(InboxFolderBy.USER, moved.item.folderBy)
        assertEquals("mgr-2", moved.manager)
        assertEquals("projects/alpha", repo.snapshot.value.records.first { it.hubItemId == "i2" }.item.folder)
        assertEquals(Triple("i2", InboxFolderMove.Set("projects/alpha"), "mgr-2"), transport.moveCalls.last())

        // Move to manual unfiled
        val unfiled = repo.moveInboxItemFolder(first, InboxFolderMove.Unfiled)
        assertNull(unfiled.item.folder)
        assertEquals(InboxFolderBy.USER, unfiled.item.folderBy)
        assertEquals(InboxFolderBy.USER, repo.snapshot.value.records.first { it.hubItemId == "i1" }.item.folderBy)

        // Hand back to AI
        val auto = repo.moveInboxItemFolder(unfiled, InboxFolderMove.LetAiDecide)
        assertNull(auto.item.folder)
        assertNull(auto.item.folderBy)
        assertNull(repo.snapshot.value.records.first { it.hubItemId == "i1" }.item.folderBy)
    }

    @Test fun degradesOnOldHub404And405WhileSurfacingTransient503() = runTest(StandardTestDispatcher()) {
        val transport = FakeTransport()
        val repo = newRepo(transport, this)

        assertEquals(
            InboxFolderState(enabled = true, rules = "Alerts to work/alerts", folders = listOf(InboxFolder("work/alerts", 1, 1))),
            repo.inboxFolders(),
        )

        transport.foldersHandler = { throw HubFailure(HubError.Protocol, status = 404, message = "Not Found") }
        assertNull(repo.inboxFolders())

        transport.foldersHandler = { throw HubFailure(HubError.Protocol, status = 405, message = "Method Not Allowed") }
        assertNull(repo.inboxFolders())

        transport.foldersHandler = { throw HubFailure(HubError.Protocol, status = 503, message = "Offline") }
        try {
            repo.inboxFolders()
            fail("Expected 503 failure to propagate")
        } catch (failure: HubFailure) {
            assertEquals(503, failure.status)
        }
    }
}
