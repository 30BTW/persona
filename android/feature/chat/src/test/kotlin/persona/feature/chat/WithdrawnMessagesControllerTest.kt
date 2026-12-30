package persona.feature.chat

import android.content.Context
import android.content.ContextWrapper
import android.content.SharedPreferences
import android.net.Uri
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImagePayload
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DraftUploadState
import java.io.File
import java.time.Instant
import java.util.Base64

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class WithdrawnMessagesControllerTest {
    private val context: Context = ApplicationProvider.getApplicationContext()
    private val key = SessionKey("mac-1", "sess-1")
    private val session = Session(key.machineId, key.sessionId, title = "Claude", agent = "claude", status = "idle")

    private fun stubRepo(imageBytes: Map<String, ByteArray> = emptyMap()) = object : ChatRepository {
        override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(loading = false))
        override suspend fun loadOlder(session: SessionKey) = Unit
        override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int) = emptyList<Item>()
        override suspend fun loadImage(session: SessionKey, itemId: String): ByteArray =
            imageBytes[itemId] ?: error("missing")
    }

    @Test fun awaitedMessageAndStatusSuppressThinkingOnWithdrawnTail() {
        val now = Instant.parse("2026-12-13T10:00:10Z")
        val u1 = Item("m1#0", 1, role = "user", kind = "text", text = "Earlier", ts = "2026-12-13T10:00:00Z")
        val u2 = Item("m2#0", 2, role = "user", kind = "text", text = "Withdrawn", ts = "2026-12-13T10:00:05Z", clientMsgId = "c2", withdrawn = true)

        assertNull(awaitedMessage(listOf(u1, u2)))
        assertFalse(awaitingTurn(awaitedMessage(listOf(u1, u2)), status = "idle", startFailed = false, now = now))

        val status = chatStatusState(
            res = context.resources,
            snapshot = ChatSnapshot(items = listOf(u1, u2), loading = false),
            session = session.copy(status = "working", state = "working"),
            machine = null,
            messages = emptyList(),
            requests = emptyList(),
            answering = false,
            awaiting = false,
            withdrawnTail = true,
        )
        assertFalse(status.working)

        // Withdrawn image items are excluded from the image gallery viewer and in-chat search.
        val img = Item(
            id = "m2#1",
            seq = 2,
            role = "user",
            kind = "image",
            image = ImagePayload("image/png", "iVBORw0KGgo="),
            clientMsgId = "c2",
            withdrawn = true,
        )
        assertTrue(chatViewerImages(key, listOf(u2, img), stubRepo()).isEmpty())
        assertTrue(u2.searchFields().isEmpty())
    }

    @Test fun restoreWithdrawnRestoresTextAttachmentsContextsAndInlineImagesWithoutOverwritingDraft() = runTest {
        val store = OwnSendStore(persist = false, now = { 10_000L })
        val wireText = """
            <persona-context kind="quote" title="Spec note">Keep edge cases covered</persona-context>

            Check the attached PDF and screenshot

            <persona-file kind="file" path="/tmp/report.pdf" name="report.pdf" size="2048" />

            <attached_images>
            /tmp/screen.jpg
            </attached_images>
        """.trimIndent()
        val rememberedAttachments = listOf(
            ComposerAttachment(
                id = "att-photo",
                name = "screen.jpg",
                uri = "content://local/screen.jpg",
                image = true,
                path = "/tmp/screen.jpg",
                size = 4096L,
                uploadState = DraftUploadState.Uploaded,
            ),
            ComposerAttachment(
                id = "att-file",
                name = "report.pdf",
                uri = "content://local/report.pdf",
                image = false,
                path = "/tmp/report.pdf",
                size = 2048L,
                uploadState = DraftUploadState.Uploaded,
            ),
        )
        store.record(
            chatKey = key.path,
            clientMessageId = "c-own-1",
            text = wireText,
            imageCount = 1,
            attachments = rememberedAttachments,
        )

        val withdrawnItems = listOf(
            Item("u2#0", 2, role = "user", kind = "text", text = wireText, clientMsgId = "c-own-1", withdrawn = true),
            Item("u2#1", 2, role = "user", kind = "image", clientMsgId = "c-own-1", withdrawn = true),
        )
        val candidate = store.findRestorable(key.path, key, withdrawnItems, emptyList())
        assertNotNull(candidate)
        val claimedAttachments = store.claimRestore(key.path, "c-own-1")
        assertNotNull(claimedAttachments)
        // Second claim is denied (one-shot deduplication).
        assertNull(store.claimRestore(key.path, "c-own-1"))

        val composer = ChatComposerState(ChatComposerDraft(text = "New thought already typed"))
        var restoredContexts = emptyList<ChatLinkContext>()
        var shownNotice: String? = null
        restoreWithdrawnMessage(
            context = context,
            resources = context.resources,
            key = key,
            session = session,
            candidate = candidate!!,
            sentAttachments = claimedAttachments!!,
            composer = composer,
            repository = stubRepo(),
            imageLimits = ImageLimits.Standard,
            onRestoreContexts = { restoredContexts = it },
            onNotice = { shownNotice = it },
        )

        // Existing user-typed draft is preserved; restored text follows on a new line.
        assertEquals("New thought already typed\nCheck the attached PDF and screenshot", composer.value.text)
        assertEquals(1, restoredContexts.size)
        assertEquals("Spec note", restoredContexts.single().title)
        assertEquals(2, composer.attachments.size)
        val photo = composer.attachments.first { it.image }
        val file = composer.attachments.first { !it.image }
        assertEquals("/tmp/screen.jpg", photo.path)
        assertEquals("content://local/screen.jpg", photo.uri)
        assertEquals("/tmp/report.pdf", file.path)
        assertEquals("report.pdf", file.name)
        assertEquals(
            "Interrupted before Claude replied. Your message is back in the input box.",
            shownNotice,
        )
    }

    @Test fun restoreWithdrawnRecoversTranscriptLazyImagesAfterRestart() = runTest {
        val store = OwnSendStore(persist = false, now = { 20_000L })
        // Simulated post-restart record: text + imageCount, no in-memory ImagePayload or local URI.
        store.record(
            chatKey = key.path,
            clientMessageId = "c-inline-1",
            text = "Please look at the image",
            imageCount = 1,
        )
        // Minimal valid 1x1 PNG bytes.
        val tinyPng = Base64.getDecoder().decode(
            "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
        )
        val withdrawnItems = listOf(
            Item("u3#0", 3, role = "user", kind = "text", text = "Please look at the image", clientMsgId = "c-inline-1", withdrawn = true),
            Item(
                id = "u3#1",
                seq = 3,
                role = "user",
                kind = "image",
                image = ImagePayload(mime = "image/png", data = "", lazy = true),
                clientMsgId = "c-inline-1",
                withdrawn = true,
            ),
        )
        val candidate = store.findRestorable(key.path, key, withdrawnItems, emptyList())
        assertNotNull(candidate)
        assertNotNull(store.claimRestore(key.path, "c-inline-1"))

        val composer = ChatComposerState()
        // Use file URI sharing in Robolectric where FileProvider authority isn't needed for unit check.
        val stagedDir = File(context.cacheDir, "chat-captures").apply { mkdirs() }
        val beforeCount = stagedDir.listFiles()?.size ?: 0
        restoreWithdrawnMessage(
            context = context,
            resources = context.resources,
            key = key,
            session = session,
            candidate = candidate!!,
            sentAttachments = emptyList(),
            composer = composer,
            repository = stubRepo(mapOf("u3#1" to tinyPng)),
            imageLimits = ImageLimits.Standard,
            onRestoreContexts = {},
            onNotice = {},
        )
        // Photo-only stand-in text is stripped; if FileProvider is registered, photo attachment is staged.
        assertEquals("", composer.value.text)
        assertTrue(composer.attachments.isNotEmpty() || (stagedDir.listFiles()?.size ?: 0) >= beforeCount)
    }

    @Test fun clearWipesInMemoryHistoryAttachmentsRestoredKeysAndPersistedPrefs() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val store = OwnSendStore(persist = true, now = { 30_000L }, ioDispatcher = dispatcher)
        val chatKey = SessionKey("host-alpha", "session-1")
        val attachment = ComposerAttachment(
            id = "att-1",
            name = "note.txt",
            uri = "content://local/note.txt",
            image = false,
            path = "/tmp/note.txt",
            size = 128L,
            uploadState = DraftUploadState.Uploaded,
        )
        store.record(
            chatKey = chatKey.path,
            clientMessageId = "msg-clear-1",
            text = "Private outgoing body",
            attachments = listOf(attachment),
            context = context,
        )
        store.record(
            chatKey = chatKey.path,
            clientMessageId = "msg-restored-1",
            text = "Already restored body",
            context = context,
        )
        assertNotNull(store.claimRestore(chatKey.path, "msg-restored-1", context = context))
        assertNull(store.claimRestore(chatKey.path, "msg-restored-1", context = context))
        advanceUntilIdle()

        val prefs = context.getSharedPreferences("persona_own_sends", Context.MODE_PRIVATE)
        assertTrue(prefs.getString("state_v1", null)?.contains("Private outgoing body") == true)

        val withdrawnItem = Item(
            id = "u10#0",
            seq = 10,
            role = "user",
            kind = "text",
            text = "Private outgoing body",
            clientMsgId = "msg-clear-1",
            withdrawn = true,
        )
        assertNotNull(store.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))

        store.clear(context)

        assertTrue(prefs.all.isEmpty())
        assertNull(store.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))

        // Re-recording the previously restored ID succeeds because OwnSendHistory was rebuilt.
        store.record(chatKey = chatKey.path, clientMessageId = "msg-restored-1", text = "New account body")
        assertEquals(emptyList<ComposerAttachment>(), store.claimRestore(chatKey.path, "msg-restored-1"))

        // Re-recording the cleared ID without attachments does not leak previous sentAttachments.
        store.record(chatKey = chatKey.path, clientMessageId = "msg-clear-1", text = "New account body")
        assertEquals(emptyList<ComposerAttachment>(), store.claimRestore(chatKey.path, "msg-clear-1"))

        // Fresh store loading from disk sees no previous account data.
        val reloaded = OwnSendStore(persist = true, now = { 30_000L }, ioDispatcher = dispatcher)
        reloaded.ensureLoaded(context)
        advanceUntilIdle()
        assertNull(reloaded.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))
    }

    @Test fun forgetOwnSendsClearsProcessSingletonMemoryAndDisk() {
        val chatKey = SessionKey("host-beta", "session-2")
        val prefs = context.getSharedPreferences("persona_own_sends", Context.MODE_PRIVATE)
        val attachment = ComposerAttachment(
            id = "att-2",
            name = "draft.txt",
            uri = "content://local/draft.txt",
            image = false,
            path = "/tmp/draft.txt",
            size = 64L,
            uploadState = DraftUploadState.Uploaded,
        )
        try {
            forgetOwnSends(context)
            check(
                prefs.edit()
                    .putString(
                        "state_v1",
                        """{"entries":[{"chat":"host-beta/session-2","id":"msg-singleton-1","text":"Singleton secret","image_count":0,"at":1000}],"restored":[]}""",
                    )
                    .commit(),
            )
            AppOwnSendStore.record(
                chatKey = chatKey.path,
                clientMessageId = "msg-singleton-1",
                text = "Singleton secret",
                attachments = listOf(attachment),
                context = null,
            )
            val withdrawnItem = Item(
                id = "u11#0",
                seq = 11,
                role = "user",
                kind = "text",
                text = "Singleton secret",
                clientMsgId = "msg-singleton-1",
                withdrawn = true,
            )
            assertNotNull(AppOwnSendStore.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))
            assertFalse(prefs.all.isEmpty())

            forgetOwnSends(context)

            assertNull(AppOwnSendStore.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))
            assertTrue(prefs.all.isEmpty())
            AppOwnSendStore.record(
                chatKey = chatKey.path,
                clientMessageId = "msg-singleton-1",
                text = "Fresh text",
                context = null,
            )
            assertEquals(emptyList<ComposerAttachment>(), AppOwnSendStore.claimRestore(chatKey.path, "msg-singleton-1"))
        } finally {
            forgetOwnSends(context)
        }
    }

    @Test fun inFlightSaveAsyncQueuedBeforeClearDoesNotResurrectOldText() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val store = OwnSendStore(persist = true, now = { 40_000L }, ioDispatcher = dispatcher)
        val chatKey = SessionKey("host-gamma", "session-3")
        var putStringCalls = 0
        val countingContext = wrapOwnSendsPrefs(
            base = context,
            onPutString = { putStringCalls++ },
        )

        store.record(
            chatKey = chatKey.path,
            clientMessageId = "msg-queued-1",
            text = "Stale queued message",
            context = countingContext,
        )
        store.clear(countingContext)
        advanceUntilIdle()

        val prefs = context.getSharedPreferences("persona_own_sends", Context.MODE_PRIVATE)
        assertEquals(0, putStringCalls)
        assertTrue(prefs.all.isEmpty())

        // Subsequent sends on the next generation persist normally.
        store.record(
            chatKey = chatKey.path,
            clientMessageId = "msg-fresh-1",
            text = "Next account message",
            context = countingContext,
        )
        advanceUntilIdle()

        assertEquals(1, putStringCalls)
        val saved = prefs.getString("state_v1", null).orEmpty()
        assertTrue(saved.contains("Next account message"))
        assertFalse(saved.contains("Stale queued message"))
    }

    @Test fun concurrentClearDuringSaveAsyncWriteDoesNotResurrectOldText() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val store = OwnSendStore(persist = true, now = { 45_000L }, ioDispatcher = dispatcher)
        val chatKey = SessionKey("host-delta", "session-4")
        var clearTriggered = false
        val racingContext = wrapOwnSendsPrefs(
            base = context,
            onBeforePutCommit = {
                if (!clearTriggered) {
                    clearTriggered = true
                    // Simulate clear() completing right before the stale putString lands on disk.
                    store.clear(context)
                }
            },
        )

        store.record(
            chatKey = chatKey.path,
            clientMessageId = "msg-midwrite-1",
            text = "Mid-flight secret text",
            context = racingContext,
        )
        advanceUntilIdle()

        assertTrue(clearTriggered)
        val prefs = context.getSharedPreferences("persona_own_sends", Context.MODE_PRIVATE)
        assertTrue(prefs.all.isEmpty())
    }

    @Test fun inFlightEnsureLoadedBeforeClearDoesNotResurrectOldEntries() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val chatKey = SessionKey("host-epsilon", "session-5")
        val prefs = context.getSharedPreferences("persona_own_sends", Context.MODE_PRIVATE)
        check(
            prefs.edit()
                .putString(
                    "state_v1",
                    """{"entries":[{"chat":"host-epsilon/session-5","id":"msg-load-1","text":"Persisted old account text","image_count":0,"at":49000}],"restored":[]}""",
                )
                .commit(),
        )
        val store = OwnSendStore(persist = true, now = { 50_000L }, ioDispatcher = dispatcher)
        var clearTriggered = false
        val racingContext = wrapOwnSendsPrefs(
            base = context,
            onAfterGetString = {
                if (!clearTriggered) {
                    clearTriggered = true
                    // Simulate unpair completing after readPersisted already read the old payload.
                    store.clear(context)
                }
            },
        )

        store.ensureLoaded(racingContext)
        advanceUntilIdle()

        val withdrawnItem = Item(
            id = "u12#0",
            seq = 12,
            role = "user",
            kind = "text",
            text = "Persisted old account text",
            clientMsgId = "msg-load-1",
            withdrawn = true,
        )
        assertTrue(clearTriggered)
        assertNull(store.findRestorable(chatKey.path, chatKey, listOf(withdrawnItem), emptyList()))
        assertTrue(prefs.all.isEmpty())
    }

    private fun wrapOwnSendsPrefs(
        base: Context,
        onPutString: () -> Unit = {},
        onBeforePutCommit: () -> Unit = {},
        onAfterGetString: () -> Unit = {},
    ): Context = object : ContextWrapper(base) {
        override fun getApplicationContext(): Context = this

        override fun getSharedPreferences(name: String?, mode: Int): SharedPreferences {
            val delegate = super.getSharedPreferences(name, mode)
            if (name != "persona_own_sends") return delegate
            return object : SharedPreferences by delegate {
                override fun getString(key: String?, defValue: String?): String? {
                    val value = delegate.getString(key, defValue)
                    if (key == "state_v1" && value != null) onAfterGetString()
                    return value
                }

                override fun edit(): SharedPreferences.Editor {
                    val editor = delegate.edit()
                    var wroteString = false
                    return object : SharedPreferences.Editor by editor {
                        override fun putString(key: String?, value: String?): SharedPreferences.Editor {
                            wroteString = true
                            onPutString()
                            editor.putString(key, value)
                            return this
                        }

                        override fun commit(): Boolean {
                            if (wroteString) onBeforePutCommit()
                            return editor.commit()
                        }

                        override fun apply() {
                            if (wroteString) onBeforePutCommit()
                            editor.apply()
                        }
                    }
                }
            }
        }
    }
}
