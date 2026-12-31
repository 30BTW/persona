package persona.core.hub

import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.HttpUrl
import okhttp3.Response
import persona.core.contracts.BotBlockedCode
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey

private const val MAX_REFUSAL_BYTES = 64L * 1024

/**
 * The chat whose request the hub refused because its bot is handled in Orca only; null for every other answer. The refusal
 * names nobody, so whose it is comes from what was [asked], of this hub alone.
 */
internal fun refusedBotChat(asked: HttpUrl, response: Response): SessionKey? {
    if (response.code != 403) return null
    val path = asked.pathSegments
    val at = path.windowed(3).indexOf(listOf("api", "v1", "sessions")).takeIf { it >= 0 } ?: return null
    val machine = path.getOrNull(at + 3)?.takeIf(String::isNotEmpty) ?: return null
    val session = path.getOrNull(at + 4)?.takeIf(String::isNotEmpty) ?: return null
    val body = runCatching { JsonCodec.parseToJsonElement(response.peekBody(MAX_REFUSAL_BYTES).string()) as? JsonObject }.getOrNull()
    val code = (body?.get("code") as? JsonPrimitive)?.takeIf { it.isString }?.content
    return SessionKey(machine, session).takeIf { code == BotBlockedCode }
}
