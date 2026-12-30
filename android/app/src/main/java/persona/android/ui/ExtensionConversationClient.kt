package persona.android.ui

import java.io.IOException
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import persona.android.ui.ExtensionConversationBinding as Binding
import persona.android.ui.ExtensionConversationFeedbackMessage as Notice
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ExtensionConversationVisit
import persona.core.contracts.api.RequestManager
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection
import persona.feature.settings.ExtensionConversationPage.ScopedVisit
import persona.feature.settings.ExtensionConversationPage.TurnTarget

/** Uses the selected group's paired transport. RequestManager also pins the exact session lookup. */
internal class ExtensionConversationClient(
    private val namespace: String?,
    private val defaultManager: String,
    private val lookup: suspend (Session, Boolean) -> Session?,
    private val request: suspend (String, JsonObject?) -> JsonObject,
) {
    constructor(namespace: String?, defaultManager: String, lookup: suspend (Session, Boolean) -> Session?, socket: OkHttpHubConnection) :
        this(namespace, defaultManager, lookup, { path, body ->
            val payload = body?.toString()?.toRequestBody("application/json".toMediaType())
            socket.request(path, if (payload == null) "GET" else "POST", payload).use {
                JsonCodec.parseToJsonElement(requireNotNull(it.body).string()).jsonObject
            }
        })

    val actions = ExtensionConversationActions(
        sendDraft = { text, visit -> run(visit) { start(text, null) } },
        startNew = { text, revision, visit -> run(visit) { start(text, revision) } },
        reconnect = { _, visit -> connect(visit) },
        retry = ::connect,
        recheck = ::connect,
    )

    suspend fun connect(visit: ExtensionConversationVisit): Binding = run(visit) {
        pendingTurn?.let { receipt(it) } ?: resolve()
    }

    private suspend fun run(visit: ExtensionConversationVisit, action: suspend ScopedVisit.() -> Binding): Binding {
        val page = visit as ScopedVisit
        return try {
            withContext(RequestManager(page.origin.manager)) {
                page.checkCurrent()
                page.action()
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            page.checkCurrent()
            val status = (failure as? HubFailure)?.status
            when {
                status == 401 || status == 403 || status == 404 -> {
                    page.revoke()
                    Binding.Unsupported()
                }
                failure is RejectedSpaceBinding -> {
                    page.clearRejectedBinding()
                    Binding.Unsupported(notice = Notice.ActionFailed)
                }
                page.pendingTurn != null -> Binding.Unsupported(notice = Notice.Uncertain)
                status == 503 -> Binding.Unsupported(notice = Notice.Unavailable)
                else -> Binding.Unsupported(notice = Notice.ActionFailed)
            }
        }
    }

    private suspend fun ScopedVisit.checkCurrent() {
        currentCoroutineContext().ensureActive()
        if (!isCurrent()) throw CancellationException("Discussion closed")
    }

    private suspend fun ScopedVisit.post(action: String, fields: JsonObject = JsonObject(emptyMap())): JsonObject {
        checkCurrent()
        // Both path segments were validated by ExtensionConversationAccess before the visit opened.
        val path = "/api/v1/extensions/${origin.extension}/-/ui/${origin.ui}/conversation/$action"
        val body = buildJsonObject {
            put("intent", JsonCodec.encodeToJsonElement(intent))
            fields.forEach { (key, value) -> put(key, value) }
        }
        return request(path, body).also { checkCurrent() }
    }

    private suspend fun ScopedVisit.resolve(completedTurn: JsonObject? = null): Binding {
        val reply = post("resolve")
        val prior = turnTarget
        var checkingSpace = "space_id" in reply || prior?.bindingSpace != null || prior?.receiptSpace != null
        try {
            val completed = completedTurn?.let { requireNotNull(it["session"] as? JsonObject) }
            checkingSpace = checkingSpace || completed?.containsKey("space") == true
            // A binding's space_id and a receipt's session.space both name the Assistant space.
            // A session's space_id identifies a terminal workspace.
            val bindingSpace = reply.string("space_id")
            val revision = reply.revision()
            val status = reply.string("status")
            if (status == "unbound" || status == "invalidated") {
                require(completed == null && (status == "unbound" || revision > 0))
                turnTarget = null
                val available = reply["start_available"] as? JsonPrimitive
                if (available == null || available.isString || available.booleanOrNull != true) {
                    return Binding.Unsupported(notice = Notice.Unavailable)
                }
                return if (status == "unbound") Binding.Unbound() else Binding.Invalidated(revision = revision)
            }
            require(status == "active" || status == "archived")
            val key = reply.boundKey()
            val archived = status == "archived"
            val same = prior?.takeIf { it.key == key && it.revision == revision }
            if (completed != null) {
                require(prior == null || (same != null && same.bindingSpace == bindingSpace))
                require(completed.string("machine_id") == key.machineId && completed.string("session_id") == key.sessionId)
            } else {
                val previousBindingSpace = same?.bindingSpace
                require(previousBindingSpace == null || previousBindingSpace == bindingSpace)
            }
            val receiptSpace = if (completed != null) completed.string("space") else same?.receiptSpace
            if (bindingSpace != null && (completed != null || receiptSpace != null)) {
                require(bindingSpace == receiptSpace)
            }
            // Older hosts can supply proof through the completed turn for this exact key and revision.
            val evidence = (bindingSpace ?: receiptSpace)?.let(::ExtensionSpace)
            val checked = verifiedExtensionConversationKey(this, key, namespace, defaultManager, evidence, archived) {
                lookup(it, archived).also { row -> checkingSpace = checkingSpace || row?.isSpace == true }
            }
            require(checked != null)
            turnTarget = evidence?.let { TurnTarget(key, revision, receiptSpace, bindingSpace) }
            return if (archived) Binding.Archived(key) else Binding.Active(key, revision = revision, space = evidence)
        } catch (invalid: IllegalArgumentException) {
            if (checkingSpace) throw RejectedSpaceBinding(invalid)
            throw invalid
        }
    }

    private suspend fun ScopedVisit.start(text: String, revision: Long?): Binding {
        check(text.isNotBlank() && pendingTurn == null && (revision == null || revision > 0))
        val id = UUID.randomUUID().toString()
        turnTarget = null
        pendingTurn = id
        val reply = try {
            post(if (revision == null) "send" else "replace", buildJsonObject {
                put("operation_id", id)
                put("text", text)
                if (revision != null) put("revision", revision)
            })
        } catch (failure: IOException) {
            checkCurrent()
            val error = failure as? HubFailure
            when {
                error?.status == 409 -> {
                    pendingTurn = null
                    if (error.code == "operation_reused") return Binding.Unsupported(notice = Notice.Reused)
                    return resolve()
                }
                (error?.status == 503 && error.code == "start_unavailable") || (error?.status ?: 0) in 400..499 -> {
                    pendingTurn = null
                    throw failure
                }
                // A lost response can already have reserved a conversation. Never repeat the write.
                else -> return receipt(id)
            }
        }
        require(reply.string("turn_id") == id && reply.string("status") == "active")
        turnTarget = TurnTarget(reply.boundKey(), reply.revision(), receiptSpace = null, bindingSpace = reply.string("space_id"))
        return receipt(id)
    }

    private suspend fun ScopedVisit.receipt(id: String): Binding {
        return withTimeoutOrNull(240_000L) { poll(id) }
            ?: Binding.Unsupported(notice = Notice.Uncertain)
    }

    private suspend fun ScopedVisit.poll(id: String): Binding {
        while (true) {
            checkCurrent()
            val turn = request("/api/v1/assistant/turns/$id", null)
            checkCurrent()
            require(turn.string("operation_id") == id)
            when (turn.string("state")) {
                "queued", "running", "recording", "pending" -> delay(600)
                "failed" -> {
                    pendingTurn = null
                    turnTarget = null
                    return Binding.Unsupported(notice = Notice.ActionFailed)
                }
                "done" -> {
                    val result = resolve(turn)
                    checkCurrent()
                    confirmTurn()
                    return result
                }
                else -> error("Unconfirmed turn")
            }
        }
    }
}

private class RejectedSpaceBinding(cause: IllegalArgumentException) : IllegalArgumentException(cause)

private fun JsonObject.string(field: String): String? {
    val value = get(field) ?: return null
    require(value is JsonPrimitive && value.isString && value.content.isNotBlank() && value.content.trim() == value.content)
    return value.content
}

private fun JsonObject.revision(): Long {
    val value = get("revision")
    require(value is JsonPrimitive && !value.isString)
    return requireNotNull(value.longOrNull).also { require(it >= 0) }
}

private fun JsonObject.boundKey(): SessionKey {
    require(revision() > 0)
    val root = requireNotNull(this["conversation"] as? JsonObject)
    return SessionKey(requireNotNull(root.string("mid")), requireNotNull(root.string("sid")))
}
