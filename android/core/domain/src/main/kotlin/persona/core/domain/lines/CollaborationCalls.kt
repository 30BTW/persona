package persona.core.domain.lines

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.canonicalMcpToolName
import persona.core.contracts.stripToolResultTimestampHeaders
import persona.core.domain.isPersonaTool

/** Persona dispatches are separate transcript rows when the reader has opted in. */
object CollaborationCalls {
    private val handlePattern = Regex("@?[a-z0-9_-]+")

    fun role(call: ToolCall): String? {
        val name = canonicalMcpToolName(call.name)
        val tool = if (isPersonaTool(name)) name.substringAfterLast("__") else name
        val input = call.use.item.toolInput as? JsonObject
        return when (tool) {
            "task_spawn" -> handle(input) ?: ""
            "agent_start" -> handle(input)
            "task_plan" -> handle((input?.get("tasks") as? JsonArray)?.singleOrNull() as? JsonObject)
            else -> null
        }
    }

    private fun handle(input: JsonObject?): String? =
        input.string("tier")?.takeIf(handlePattern::matches)?.removePrefix("@")

    data class Receipt(val sessionId: String, val model: String?)

    fun receipt(item: LineItem?): Receipt? {
        val text = stripToolResultTimestampHeaders(item?.text.orEmpty()).trimStart()
        if (!text.startsWith('{')) return null
        val body = runCatching { JsonCodec.parseToJsonElement(text) as? JsonObject }.getOrNull()
        val session = body.string("session_id")?.takeIf(String::isNotBlank) ?: return null
        val launch = body?.get("launch") as? JsonObject
        return Receipt(session, launch.string("actual_model")?.takeIf(String::isNotBlank) ?: launch.string("model"))
    }

    private fun JsonObject?.string(key: String): String? =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
}
