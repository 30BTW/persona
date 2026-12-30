package persona.feature.chat

import android.content.Context
import android.content.res.Resources
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImagePayload
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.OutboxMessage
import persona.core.designsystem.AppFeedback
import persona.core.domain.OwnSendHistory
import persona.core.domain.OwnSendRecord
import persona.core.domain.WithdrawnCandidate
import persona.core.domain.WithdrawnMessages
import java.util.Base64

private data class PersistedOwnSend(
    val chat: String,
    val id: String,
    val text: String,
    val imageCount: Int = 0,
    val at: Long = 0L,
)

private data class PersistedOwnSendsState(
    val entries: List<PersistedOwnSend> = emptyList(),
    val restored: List<String> = emptyList(),
)

private fun encodePersistedOwnSendsState(state: PersistedOwnSendsState): String = buildJsonObject {
    put(
        "entries",
        buildJsonArray {
            state.entries.forEach { entry ->
                add(
                    buildJsonObject {
                        put("chat", entry.chat)
                        put("id", entry.id)
                        put("text", entry.text)
                        put("image_count", entry.imageCount)
                        put("at", entry.at)
                    },
                )
            }
        },
    )
    put(
        "restored",
        buildJsonArray {
            state.restored.forEach { add(JsonPrimitive(it)) }
        },
    )
}.toString()

private fun decodePersistedOwnSendsState(raw: String): PersistedOwnSendsState? {
    val root = JsonCodec.parseToJsonElement(raw) as? JsonObject ?: return null
    val entries = (root["entries"] as? JsonArray).orEmpty().mapNotNull { element ->
        val obj = element as? JsonObject ?: return@mapNotNull null
        val chat = obj["chat"]?.jsonPrimitive?.contentOrNull ?: return@mapNotNull null
        val id = obj["id"]?.jsonPrimitive?.contentOrNull ?: return@mapNotNull null
        val text = obj["text"]?.jsonPrimitive?.contentOrNull ?: return@mapNotNull null
        val imageCount = obj["image_count"]?.jsonPrimitive?.intOrNull ?: 0
        val at = obj["at"]?.jsonPrimitive?.longOrNull ?: 0L
        PersistedOwnSend(chat = chat, id = id, text = text, imageCount = imageCount, at = at)
    }
    val restored = (root["restored"] as? JsonArray).orEmpty().mapNotNull { element ->
        (element as? JsonPrimitive)?.contentOrNull
    }
    return PersistedOwnSendsState(entries = entries, restored = restored)
}

/**
 * Device-local record of recent outgoing messages and already-restored withdrawn IDs (#24231, #24370).
 *
 * Text, image counts, and restored IDs persist to app-private SharedPreferences off the main thread so an app restart
 * neither forgets a recent send nor restores the same withdrawn message twice. Local attachment metadata and inline
 * image payloads stay in memory for the newest sends only.
 */
internal class OwnSendStore(
    private val persist: Boolean = true,
    private val now: () -> Long = System::currentTimeMillis,
    ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val lock = Any()
    private val prefsLock = Any()
    private var generation = 0L
    private var history = OwnSendHistory()
    private val sentAttachments = LinkedHashMap<String, List<ComposerAttachment>>()
    private val ioScope = CoroutineScope(SupervisorJob() + ioDispatcher)
    private var loadStarted = !persist
    private val loadedState = MutableStateFlow(!persist)
    val loaded: StateFlow<Boolean> = loadedState.asStateFlow()

    fun ensureLoaded(context: Context) {
        if (!persist) return
        val loadGeneration = synchronized(lock) {
            if (loadStarted) return
            loadStarted = true
            generation
        }
        val appContext = context.applicationContext
        ioScope.launch {
            val saved = synchronized(prefsLock) {
                if (synchronized(lock) { generation != loadGeneration }) null
                else readPersisted(appContext)
            }
            synchronized(lock) {
                if (generation != loadGeneration) return@synchronized
                if (saved != null) {
                    history.adopt(
                        savedEntries = saved.entries.map {
                            OwnSendRecord(
                                chatKey = it.chat,
                                clientMessageId = it.id,
                                text = it.text,
                                imageCount = it.imageCount,
                                sentAtMillis = it.at,
                            )
                        },
                        savedRestored = saved.restored,
                        nowMillis = now(),
                    )
                }
                loadedState.value = true
            }
        }
    }

    fun record(
        chatKey: String,
        clientMessageId: String,
        text: String,
        imageCount: Int = 0,
        attachments: List<ComposerAttachment> = emptyList(),
        images: List<ImagePayload> = emptyList(),
        context: Context? = null,
    ) {
        if (chatKey.isBlank() || clientMessageId.isBlank()) return
        val at = now()
        val persisted = synchronized(lock) {
            history.record(
                chatKey = chatKey,
                clientMessageId = clientMessageId,
                text = text,
                imageCount = maxOf(imageCount, attachments.count { it.image }),
                sentAtMillis = at,
                images = images,
                nowMillis = at,
            )
            val key = OwnSendHistory.restoredKey(chatKey, clientMessageId)
            sentAttachments.remove(key)
            if (attachments.isNotEmpty()) {
                sentAttachments[key] = attachments.toList()
                while (sentAttachments.size > OwnSendHistory.DEFAULT_MAX_WITH_IMAGES) {
                    sentAttachments.remove(sentAttachments.keys.first())
                }
            }
            if (persist) snapshotPersistedLocked() to generation else null
        }
        if (persisted != null && context != null) {
            saveAsync(context.applicationContext, persisted.first, persisted.second)
        }
    }

    fun discard(chatKey: String, clientMessageId: String, context: Context? = null) {
        if (chatKey.isBlank() || clientMessageId.isBlank()) return
        val persisted = synchronized(lock) {
            history.discard(chatKey, clientMessageId)
            sentAttachments.remove(OwnSendHistory.restoredKey(chatKey, clientMessageId))
            if (persist) snapshotPersistedLocked() to generation else null
        }
        if (persisted != null && context != null) {
            saveAsync(context.applicationContext, persisted.first, persisted.second)
        }
    }

    fun findRestorable(
        chatKey: String,
        sessionKey: SessionKey,
        items: List<Item>,
        pending: List<OutboxMessage>,
    ): WithdrawnCandidate? = synchronized(lock) {
        WithdrawnMessages.findRestorable(chatKey, sessionKey, items, pending, history)
    }

    /**
     * Atomically claims restoring [clientMessageId] once. Returns its remembered local attachments (possibly empty) on
     * the first claim, or `null` when already restored.
     */
    fun claimRestore(
        chatKey: String,
        clientMessageId: String,
        context: Context? = null,
    ): List<ComposerAttachment>? {
        val (claimed, attachments, persisted) = synchronized(lock) {
            if (!history.claimRestore(chatKey, clientMessageId)) {
                Triple(false, emptyList<ComposerAttachment>(), null)
            } else {
                val key = OwnSendHistory.restoredKey(chatKey, clientMessageId)
                val kept = sentAttachments.remove(key).orEmpty()
                Triple(true, kept, if (persist) snapshotPersistedLocked() to generation else null)
            }
        }
        if (!claimed) return null
        if (persisted != null && context != null) {
            saveAsync(context.applicationContext, persisted.first, persisted.second)
        }
        return attachments
    }

    /**
     * Clears in-memory history, remembered attachments, and persisted preferences for the current pairing.
     * Bumping [generation] prevents in-flight async loads or writes from resurrecting cleared messages.
     */
    fun clear(context: Context? = null) {
        val appContext = context?.applicationContext
        synchronized(prefsLock) {
            synchronized(lock) {
                generation++
                history = OwnSendHistory()
                sentAttachments.clear()
                if (appContext != null || !persist) {
                    loadStarted = true
                    loadedState.value = true
                }
            }
            if (persist && appContext != null) {
                check(
                    appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                        .edit()
                        .clear()
                        .commit(),
                )
            }
        }
    }

    private fun snapshotPersistedLocked(): PersistedOwnSendsState = PersistedOwnSendsState(
        entries = history.snapshotEntries().map {
            PersistedOwnSend(
                chat = it.chatKey,
                id = it.clientMessageId,
                text = it.text,
                imageCount = it.imageCount,
                at = it.sentAtMillis,
            )
        },
        restored = history.snapshotRestored(),
    )

    private fun saveAsync(appContext: Context, state: PersistedOwnSendsState, writeGeneration: Long) {
        ioScope.launch {
            val _ = runCatching {
                if (synchronized(lock) { generation != writeGeneration }) return@runCatching
                val encoded = encodePersistedOwnSendsState(state)
                synchronized(prefsLock) {
                    if (synchronized(lock) { generation != writeGeneration }) return@runCatching
                    appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                        .edit()
                        .putString(PREFS_KEY, encoded)
                        .commit()
                    if (synchronized(lock) { generation != writeGeneration }) {
                        appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                            .edit()
                            .clear()
                            .commit()
                    }
                }
            }
        }
    }

    private fun readPersisted(appContext: Context): PersistedOwnSendsState? = runCatching {
        val raw = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(PREFS_KEY, null)
            ?.takeIf(String::isNotBlank) ?: return null
        decodePersistedOwnSendsState(raw)
    }.getOrNull()

    private companion object {
        const val PREFS_NAME = "persona_own_sends"
        const val PREFS_KEY = "state_v1"
    }
}

internal val AppOwnSendStore = OwnSendStore(persist = true)
internal val LocalOwnSendStore = staticCompositionLocalOf { AppOwnSendStore }

/** Clears device-local sent-message memory and persisted preferences when unpairing or signing out. */
fun forgetOwnSends(context: Context) {
    AppOwnSendStore.clear(context)
}

/**
 * Restores a withdrawn message sent by this device into [composer] without overwriting any newer draft text the user
 * has already typed: appends restored words on a new line if needed, restores quoted contexts into the context bar,
 * restores uploaded files/videos/photos (re-attaching remembered local URIs when available), and recovers inline or
 * transcript image items off the main thread.
 */
internal suspend fun restoreWithdrawnMessage(
    context: Context,
    resources: Resources,
    key: SessionKey,
    session: Session,
    candidate: WithdrawnCandidate,
    sentAttachments: List<ComposerAttachment>,
    composer: ChatComposerState,
    repository: ChatRepository,
    imageLimits: ImageLimits,
    onRestoreContexts: (List<ChatLinkContext>) -> Unit,
    onNotice: (String) -> Unit,
) {
    var restoreText = candidate.send.text
    var inlineImages = candidate.send.images
    val pathsInText = composerPhotoCount(restoreText)
    if (candidate.send.imageCount > 0 && inlineImages.isEmpty() && pathsInText == 0) {
        val transcriptPhotoPaths = candidate.items
            .asSequence()
            .filter { it.kind == "text" && !it.text.isNullOrBlank() }
            .flatMap { extractAttachedImagePaths(it.text.orEmpty()).asSequence() }
            .distinct()
            .toList()
        if (transcriptPhotoPaths.isNotEmpty()) {
            val block = "<attached_images>\n${transcriptPhotoPaths.joinToString("\n")}\n</attached_images>"
            restoreText = listOf(restoreText, block).filter(String::isNotBlank).joinToString("\n\n")
        } else {
            inlineImages = recoverWithdrawnImagePayloads(key, candidate.items, repository)
        }
    }

    val restoredContexts = composer.restoreQueued(restoreText, photosBeside = inlineImages.size)
    if (restoredContexts.isNotEmpty()) onRestoreContexts(restoredContexts)

    if (sentAttachments.isNotEmpty()) {
        mergeRememberedAttachments(composer, sentAttachments)
    }

    if (inlineImages.isNotEmpty()) {
        val staged = withContext(Dispatchers.IO) {
            restoredPhotos(context, inlineImages, limits = imageLimits)
        }
        if (staged.attachments.isNotEmpty()) {
            composer.restorePhotos(staged.attachments)
        }
    }

    onNotice(resources.getString(R.string.chat_withdrawn_restored, chatAgentName(session)))
}

private val withdrawnAttachedImagesRe = Regex("<attached_images>([\\s\\S]*?)</attached_images>")

private fun extractAttachedImagePaths(text: String): List<String> =
    withdrawnAttachedImagesRe.findAll(text)
        .flatMap { it.groupValues[1].replace("\r\n", "\n").splitToSequence('\n') }
        .filter { '\r' !in it }
        .map { it.trim().removePrefix("path:").trim() }
        .filter { persona.core.contracts.isRemoteAttachmentPath(it, allowHome = true) }
        .distinct()
        .toList()

private fun mergeRememberedAttachments(composer: ChatComposerState, remembered: List<ComposerAttachment>) {
    val byPath = remembered.mapNotNull { att -> att.path?.let { it to att } }.toMap()
    val enriched = composer.attachments.map { existing ->
        val saved = existing.path?.let(byPath::get)
        if (saved != null && existing.uri.isEmpty() && saved.uri.isNotEmpty()) {
            existing.copy(
                name = saved.name.ifBlank { existing.name },
                uri = saved.uri,
                size = saved.size ?: existing.size,
                duration = saved.duration ?: existing.duration,
                scaledBytes = saved.scaledBytes ?: existing.scaledBytes,
            )
        } else {
            existing
        }
    }
    val existingPaths = enriched.mapNotNullTo(HashSet()) { it.path }
    val existingUris = enriched.mapNotNullTo(HashSet()) { it.uri.takeIf(String::isNotEmpty) }
    val missing = remembered.filter { saved ->
        (saved.path == null || saved.path !in existingPaths) &&
            (saved.uri.isEmpty() || saved.uri !in existingUris)
    }
    if (enriched != composer.attachments || missing.isNotEmpty()) {
        composer.attachments = enriched + missing
    }
}

private suspend fun recoverWithdrawnImagePayloads(
    key: SessionKey,
    items: List<Item>,
    repository: ChatRepository,
): List<ImagePayload> = withContext(Dispatchers.IO) {
    items.filter { it.kind == "image" }.mapNotNull { item ->
        val inline = item.image?.data?.takeIf { it.isNotEmpty() && item.image?.lazy != true }
        if (inline != null) {
            ImagePayload(mime = item.image?.mime?.ifBlank { "image/png" } ?: "image/png", data = inline)
        } else {
            try {
                val bytes = repository.loadImage(key, item.id)
                if (bytes.isEmpty() || bytes.size > COMPACT_RESEND_MAX_IMAGE_BYTES) null
                else ImagePayload(
                    mime = item.image?.mime?.ifBlank { "image/png" } ?: "image/png",
                    data = Base64.getEncoder().encodeToString(bytes),
                )
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                null
            }
        }
    }
}

@Composable
internal fun WithdrawnMessageRestoreEffect(
    key: SessionKey,
    snapshot: ChatSnapshot,
    session: Session?,
    readOnly: Boolean,
    canSend: Boolean,
    messages: List<OutboxMessage>,
    composer: ChatComposerState,
    repository: ChatRepository,
    imageLimits: ImageLimits,
    sendFlight: ChatSendFlightController,
    ownSendStore: OwnSendStore,
    linkContexts: MutableState<List<ChatLinkContext>>,
    notice: MutableState<String?>,
    feedback: AppFeedback?,
    res: Resources,
    context: Context,
    scope: CoroutineScope,
) {
    LaunchedEffect(ownSendStore, context) {
        ownSendStore.ensureLoaded(context)
    }
    val loaded by ownSendStore.loaded.collectAsStateWithLifecycle()
    LaunchedEffect(
        loaded,
        key,
        snapshot.items,
        snapshot.verified,
        snapshot.anchored,
        snapshot.partial,
        snapshot.loading,
        readOnly,
        canSend,
        session?.key,
        messages,
    ) {
        if (!loaded || readOnly || !canSend || session == null) return@LaunchedEffect
        if (snapshot.loading || !snapshot.verified || !snapshot.anchored || snapshot.partial) return@LaunchedEffect
        val candidate = ownSendStore.findRestorable(key.path, key, snapshot.items, messages) ?: return@LaunchedEffect
        val sentAttachments = ownSendStore.claimRestore(key.path, candidate.send.clientMessageId, context) ?: return@LaunchedEffect
        sendFlight.cancelSend(candidate.send.clientMessageId)
        scope.launch {
            restoreWithdrawnMessage(
                context = context,
                resources = res,
                key = key,
                session = session,
                candidate = candidate,
                sentAttachments = sentAttachments,
                composer = composer,
                repository = repository,
                imageLimits = imageLimits,
                onRestoreContexts = { restored ->
                    linkContexts.value = restored.fold(linkContexts.value, ::withQuote)
                },
                onNotice = { msg ->
                    val current = notice.value
                    if (current == res.getString(R.string.chat_composer_interrupt_requested) ||
                        current == res.getString(R.string.chat_action_interrupt_sent)
                    ) {
                        notice.value = null
                    }
                    if (feedback?.notice(msg) != true) notice.value = msg
                },
            )
        }
    }
}
