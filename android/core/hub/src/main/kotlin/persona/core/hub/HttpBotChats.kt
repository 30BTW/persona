package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChatList
import persona.core.contracts.api.BotChatsApi
import persona.core.contracts.api.BotTarget

/**
 * A bot's chats over `/api/v1/agents/sessions/{row}/chats` (docs/protocol/protocol.md "An Orca bot's row"). An answer
 * that names another bot, computer or chat is a protocol failure: nothing is ever opened by an identity that differs.
 */
class HttpBotChats(
    private val connection: OkHttpHubConnection,
    private val isCurrent: () -> Boolean = { true },
) : BotChatsApi {
    override suspend fun list(target: BotTarget): BotChatList {
        val answer = request(target, emptyList()).about(target)
        val listed = when (val rows = answer["chats"]) {
            is JsonArray -> rows
            JsonNull -> emptyList() // How an empty list may read.
            else -> throw protocol()
        }
        val chats = listed.mapNotNull { (it as? JsonObject)?.let(::chat) }
        return BotChatList(target, chats.distinctBy(BotChat::chatId), canCreate = answer.flag("canCreate"))
    }

    override suspend fun open(target: BotTarget, chatId: String): SessionKey {
        val answer = request(target, listOf("open"), body(target) { put("chatId", chatId) }).about(target)
        if (answer.text("chatId") != chatId) throw protocol()
        return answer.session(target)
    }

    override suspend fun create(target: BotTarget, clientId: String): SessionKey {
        val answer = request(target, emptyList(), body(target) { put("clientId", clientId) }).about(target)
        if (answer.text("chatId") == null) throw protocol()
        return answer.session(target)
    }

    private fun body(target: BotTarget, more: kotlinx.serialization.json.JsonObjectBuilder.() -> Unit) = buildJsonObject {
        put("machineId", target.machineId)
        put("botId", target.botId)
        more()
    }

    private suspend fun request(target: BotTarget, tail: List<String>, body: JsonObject? = null): JsonObject {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val path = HttpUrl.Builder().scheme("https").host("example.com").apply {
            (listOf("api", "v1", "agents", "sessions", target.rowId, "chats") + tail).forEach(::addPathSegment)
        }.build().encodedPath
        val text = connection.request(path, if (body == null) "GET" else "POST",
            body?.toString()?.toRequestBody("application/json".toMediaType()),
            // The hub asks the bot's computer, which may first have to start the chat.
            readTimeoutSeconds = if (body == null) READ_SECONDS else WRITE_SECONDS).use { it.body?.string().orEmpty() }
        if (!isCurrent()) throw CancellationException("Pairing changed")
        return runCatching { JsonCodec.parseToJsonElement(text) as? JsonObject }.getOrNull() ?: throw protocol()
    }

    private fun JsonObject.about(target: BotTarget): JsonObject =
        if (text("machineId") == target.machineId && text("botId") == target.botId) this else throw protocol()

    private fun JsonObject.session(target: BotTarget) = SessionKey(target.machineId, text("sessionId") ?: throw protocol())

    private fun chat(row: JsonObject): BotChat? = BotChat(
        chatId = row.text("chatId") ?: return null,
        sessionId = row.text("sessionId"),
        title = row.text("title"),
        home = row.flag("home"),
        automatic = row.flag("automatic"),
        closed = row.flag("closed"),
        canOpen = row.flag("canOpen"),
        lastActiveMs = (row["lastActiveMs"] as? JsonPrimitive)?.longOrNull?.coerceAtLeast(0) ?: 0,
    )

    private fun JsonObject.flag(key: String) = (this[key] as? JsonPrimitive)?.takeUnless { it.isString }?.booleanOrNull == true
    private fun JsonObject.text(key: String) =
        (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty)

    internal companion object {
        const val READ_SECONDS = 30L
        /**
         * The hub answers a start or an open within 50 s, though the work may go on behind it. Its answer has to come before
         * this phone gives up on it; there is no shorter limit on the call.
         */
        const val WRITE_SECONDS = 100L
        private fun protocol() = HubFailure(HubError.Protocol)
    }
}
