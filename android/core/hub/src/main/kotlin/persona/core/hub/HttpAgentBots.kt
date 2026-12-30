package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotsApi

/**
 * Reads the user's bots from `GET /api/v1/agents/sessions` over the live connection. A hub without the route has none; any
 * other failure is thrown, so the caller keeps what it had.
 */
class HttpAgentBots(
    private val connection: OkHttpHubConnection,
    private val isCurrent: () -> Boolean = { true },
) : AgentBotsApi {
    override suspend fun read(): List<AgentBot> = get(PATH)?.let(AgentBot::decodeList).orEmpty()

    override suspend fun pins(): Set<String> {
        val answer = JsonCodec.parseToJsonElement(get(PREFS) ?: return emptySet()) as? JsonObject ?: throw HubFailure(HubError.Protocol)
        return (answer["pins"] as? JsonArray).orEmpty().mapNotNullTo(HashSet()) { (it as? JsonPrimitive)?.takeIf { id -> id.isString }?.content }
    }

    /** The answer's words; null from a hub without the route. */
    private suspend fun get(path: String): String? {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val body = try {
            connection.request(path).use { it.body?.string().orEmpty() }
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) return null
            throw failure
        }
        if (!isCurrent()) throw CancellationException("Pairing changed")
        return body
    }

    private companion object {
        const val PATH = "/api/v1/agents/sessions"
        const val PREFS = "/api/v1/agents/prefs"
    }
}
