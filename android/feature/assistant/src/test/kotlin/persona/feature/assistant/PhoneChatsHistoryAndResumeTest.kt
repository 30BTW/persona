package persona.feature.assistant

import android.app.Application
import android.content.ComponentName
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.test.core.app.ActivityScenario
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConversationGroup
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.navigation.PhoneChatChoice
import persona.core.domain.navigation.PhoneChatScope

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
class PhoneChatsHistoryAndResumeTest {
    @get:Rule val rule = createEmptyComposeRule()
    private fun session(
        id: String,
        manager: String = "assistant",
        archived: Boolean = false,
        tags: List<String> = emptyList(),
        origin: String? = null,
    ) = Session(
        machineId = "box",
        sessionId = id,
        title = id,
        manager = manager,
        status = "idle",
        assistant = true,
        archived = archived,
        tags = tags,
        origin = origin,
    )

    @Test
    fun resumeControllerScopesChoicesAndBarsPerPairingAndAssistant() {
        val context = ApplicationProvider.getApplicationContext<Application>()
        val store = PhoneChatResumeStore(context)
        val controller = PhoneChatResumeController(store)
        val scope1 = PhoneChatScope("pair-a", "assistant")
        val scope2 = PhoneChatScope("pair-a", "second")
        val scope3 = PhoneChatScope("pair-b", "assistant")
        val main = SessionKey("box", "main")
        val chat = session("ordinary")

        // No saved choice -> Main Chat.
        assertEquals(
            PhoneChatChoice.Main,
            controller.resume(scope1, main, listOf(session("main"), chat)),
        )

        // Explicit conversation selection persists under scope1.
        controller.noteExplicitSelection(chat.key, scope1, main, listOf(session("main"), chat))
        controller.saveBar(listOf("agents", "inbox"), scope1)
        assertEquals(PhoneChatChoice.Conversation(chat.key), store.readChoice(scope1))
        assertEquals(listOf("agents", "inbox"), store.readBar(scope1))

        // Different assistant or replacement pairing cannot read scope1's choice or bar.
        assertEquals(PhoneChatChoice.Main, controller.resume(scope2, main, listOf(session("main"), chat)))
        assertNull(controller.bar)
        assertEquals(PhoneChatChoice.Main, controller.resume(scope3, main, listOf(session("main"), chat)))
        assertNull(controller.bar)

        // Returning to scope1 restores the conversation even when list is partial/empty.
        assertEquals(
            PhoneChatChoice.Conversation(chat.key),
            controller.resume(scope1, main, emptyList()),
        )
        assertEquals(listOf("agents", "inbox"), controller.bar)
        assertFalse(controller.reconcile(chat.key, main, emptyList()))

        // Archived update triggers fallback to Main Chat and clears saved choice.
        assertTrue(controller.reconcile(chat.key, main, listOf(chat.copy(archived = true))))
        assertEquals(PhoneChatChoice.Main, controller.choice)
        assertEquals(PhoneChatChoice.Main, store.readChoice(scope1))
    }

    @Test
    fun starterChoiceAndExplicitOpenBeatStaleRestoration() {
        val context = ApplicationProvider.getApplicationContext<Application>()
        val controller = PhoneChatResumeController(PhoneChatResumeStore(context))
        val scope = PhoneChatScope("pair-starter", "assistant")
        val main = SessionKey("box", "main")
        val chat = session("ordinary")

        controller.resume(scope, main, listOf(session("main"), chat))
        controller.noteExplicitSelection(null, scope, main, listOf(session("main"), chat))
        assertEquals(PhoneChatChoice.Starter, controller.choice)

        // Re-resuming keeps Starter instead of jumping to Main.
        val controller2 = PhoneChatResumeController(PhoneChatResumeStore(context))
        assertEquals(PhoneChatChoice.Starter, controller2.resume(scope, main, listOf(session("main"), chat)))

        // Direct open before list arrives waits for row, never falls back, and persists once row lands.
        val lateKey = SessionKey("box", "late")
        controller2.noteExplicitSelection(lateKey, scope, main, emptyList())
        assertFalse(controller2.fallbackFrom(lateKey))
        assertFalse(controller2.reconcile(lateKey, main, listOf(session("late"))))
        assertEquals(PhoneChatChoice.Conversation(lateKey), controller2.choice)
    }

    @Test
    fun programmaticRestorationPreservesRestoringAcrossPartialListUntilReconciled() {
        val context = ApplicationProvider.getApplicationContext<Application>()
        val store = PhoneChatResumeStore(context)
        val scope = PhoneChatScope("pair-partial-reconcile", "assistant")
        val main = SessionKey("box", "main")
        val savedChat = session("saved-chat")
        store.writeChoice(scope, PhoneChatChoice.Conversation(savedChat.key))

        val controller = PhoneChatResumeController(store)
        val resumed = controller.resume(scope, main, emptyList())
        assertEquals(PhoneChatChoice.Conversation(savedChat.key), resumed)
        assertEquals(savedChat.key, controller.restoring)

        // Simulate AssistantScreen's LaunchedEffect(ctx.active) firing right after programmatic open.
        controller.markProgrammaticApply(resumed)
        controller.observeActiveSelection(savedChat.key, scope, main, emptyList())
        assertEquals(savedChat.key, controller.restoring)

        // A second observation of the same restoring key while list is still partial also keeps restoring intact.
        controller.observeActiveSelection(savedChat.key, scope, main, emptyList())
        assertEquals(savedChat.key, controller.restoring)
        assertFalse(controller.reconcile(savedChat.key, main, emptyList()))

        // When the row later arrives as archived, reconcile falls back to Main Chat.
        assertTrue(controller.reconcile(savedChat.key, main, listOf(savedChat.copy(archived = true))))
        assertNull(controller.restoring)
        assertEquals(PhoneChatChoice.Main, controller.choice)
        assertEquals(PhoneChatChoice.Main, store.readChoice(scope))

        // Repeat with an unlisted row and an other-assistant row.
        for (invalidRow in listOf(savedChat.copy(unlisted = true), savedChat.copy(manager = "second"))) {
            store.writeChoice(scope, PhoneChatChoice.Conversation(savedChat.key))
            val c = PhoneChatResumeController(store)
            val target = c.resume(scope, main, emptyList())
            c.markProgrammaticApply(target)
            c.observeActiveSelection(savedChat.key, scope, main, emptyList())
            assertEquals(savedChat.key, c.restoring)
            assertTrue(c.reconcile(savedChat.key, main, listOf(invalidRow)))
            assertEquals(PhoneChatChoice.Main, c.choice)
        }
    }

    @Test
    fun historyProjectionKeepsPinnedCustomGroupsAndChatsSeparate() {
        val main = session("main")
        val pinnedChat = session("pin-1")
        val workChat = session("work-1", tags = listOf("Work"))
        val ordinary = session("chat-1")
        val bg = session("bg-sup")
        val taskChat = session("task-1", origin = "task")

        val groups = ConversationGroups(
            main = main,
            directions = emptyList(),
            others = listOf(workChat, ordinary, bg, taskChat),
            names = emptyMap(),
            counts = emptyMap(),
            mainSession = main.key,
            background = bg.sessionId,
            pinned = listOf(pinnedChat),
            pinnedIds = setOf(pinnedChat.sessionId),
            effectiveGroups = listOf(ConversationGroup("Work", "blue")),
            conversationPinsSupported = true,
            conversationGroupsEditable = true,
        )
        val projection = buildPhoneHistoryProjection(groups, includeTaskChats = false)
        assertEquals(listOf("pin-1"), projection.pinned.map { it.sessionId })
        assertEquals(listOf("Work"), projection.customGroups.map { it.group.tag })
        assertEquals(listOf("work-1"), projection.customGroups.first().items.map { it.sessionId })
        assertEquals(listOf("chat-1"), projection.chats.map { it.sessionId })
    }

    @Test
    fun pinnedRowSwipeOnlyUnpinsAndBlocksArchiveDuringOptimisticUnpin() {
        val main = SessionKey("box", "main")
        val row = session("chat-1")
        var unpinned = false
        var archived = false

        // Pinned row -> swipe ONLY offers Unpin, never Archive.
        val pinnedSwipe = resolvePhoneHistorySwipe(
            session = row,
            section = PhoneHistorySection.Pinned,
            mainSession = main,
            backgroundId = null,
            isLeader = false,
            hubConnected = true,
            pinsSupported = true,
            pinPending = false,
            groupWritePending = false,
            unpinLabel = "Unpin",
            archiveLabel = "Archive",
            onUnpin = { unpinned = true },
            onArchive = { archived = true },
        )
        assertNotNull(pinnedSwipe)
        assertEquals("Unpin", pinnedSwipe!!.label)
        pinnedSwipe.onTrigger()
        assertTrue(unpinned)
        assertFalse(archived)

        // Optimistic unpin in flight -> row temporarily in Chats cannot be archived.
        val pendingUnpinSwipe = resolvePhoneHistorySwipe(
            session = row,
            section = PhoneHistorySection.Chats,
            mainSession = main,
            backgroundId = null,
            isLeader = false,
            hubConnected = true,
            pinsSupported = true,
            pinPending = true,
            groupWritePending = false,
            unpinLabel = "Unpin",
            archiveLabel = "Archive",
            onUnpin = { unpinned = true },
            onArchive = { archived = true },
        )
        assertNull(pendingUnpinSwipe)

        // Custom group row -> no swipe-to-archive.
        val groupedSwipe = resolvePhoneHistorySwipe(
            session = row,
            section = PhoneHistorySection.Grouped,
            mainSession = main,
            backgroundId = null,
            isLeader = false,
            hubConnected = true,
            pinsSupported = true,
            pinPending = false,
            groupWritePending = false,
            unpinLabel = "Unpin",
            archiveLabel = "Archive",
            onUnpin = { unpinned = true },
            onArchive = { archived = true },
        )
        assertNull(groupedSwipe)

        // Ordinary ungrouped chat when not pending -> Archive is offered.
        val chatSwipe = resolvePhoneHistorySwipe(
            session = row,
            section = PhoneHistorySection.Chats,
            mainSession = main,
            backgroundId = null,
            isLeader = false,
            hubConnected = true,
            pinsSupported = true,
            pinPending = false,
            groupWritePending = false,
            unpinLabel = "Unpin",
            archiveLabel = "Archive",
            onUnpin = { unpinned = true },
            onArchive = { archived = true },
        )
        assertNotNull(chatSwipe)
        assertEquals("Archive", chatSwipe!!.label)
    }

    @Test
    fun rendersLightAndDarkPhoneHistoryOverlayWithPinnedGroupsAndChats() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        val main = session("main")
        val pinned = session("pin-trip").copy(title = "Weekend Trip")
        val grouped = session("work-review", tags = listOf("Work")).copy(title = "Quarterly Review")
        val ordinary = session("dinner-ideas").copy(title = "Dinner Ideas")
        val groups = ConversationGroups(
            main = main,
            directions = emptyList(),
            others = listOf(grouped, ordinary),
            names = emptyMap(),
            counts = emptyMap(),
            mainSession = main.key,
            pinned = listOf(pinned),
            pinnedIds = setOf(pinned.sessionId),
            effectiveGroups = listOf(ConversationGroup("Work", "blue")),
            conversationPinsSupported = true,
            conversationGroupsEditable = true,
        )
        var dark by mutableStateOf(false)
        val outDir = File("build/phone-chats-history-shots").apply { mkdirs() }
        ActivityScenario.launch(ComponentActivity::class.java).use { scenario ->
            scenario.onActivity { activity ->
                activity.setContent {
                    PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                        Box(
                            Modifier
                                .testTag("phone-history-shot")
                                .width(400.dp)
                                .height(800.dp)
                                .background(PersonaTheme.palette.background),
                        ) {
                            PhoneChatsHistoryContent(
                                query = "",
                                onQuery = {},
                                groups = groups,
                                active = pinned.key,
                                hasMain = true,
                                hubConnected = true,
                                includeTaskChats = false,
                                isPinPending = { false },
                                onMain = {},
                                onOpen = {},
                                onNew = {},
                                onSettings = {},
                                onClose = {},
                                onCopy = {},
                                onArchive = {},
                                onDelete = null,
                                canDelete = { false },
                                onPin = {},
                                onRename = {},
                                onEditTags = null,
                                onDiagnostics = null,
                                onEnd = null,
                                archivedCount = 2,
                                onArchived = {},
                                found = null,
                                searchPartial = false,
                                groupController = null,
                                switcher = null,
                            )
                        }
                    }
                }
            }
            var lightPixel: Int? = null
            for (d in listOf(false, true)) {
                dark = d
                Snapshot.sendApplyNotifications()
                rule.waitForIdle()
                rule.onNodeWithTag("phone-chats-history").assertIsDisplayed()
                rule.onNodeWithTag("phone-history-main").assertIsDisplayed()
                rule.onNodeWithTag("phone-history-pinned-heading").assertIsDisplayed()
                rule.onNodeWithTag("phone-history-chats-heading").assertIsDisplayed()
                rule.onNodeWithText("Weekend Trip").assertIsDisplayed()
                rule.onNodeWithText("Work").assertIsDisplayed()
                rule.onNodeWithText("Dinner Ideas").assertIsDisplayed()
                val bitmap = rule.onNodeWithTag("phone-history-shot").captureToImage().asAndroidBitmap()
                if (!d) lightPixel = bitmap.getPixel(10, 10)
                else assertTrue("light and dark must differ", lightPixel != bitmap.getPixel(10, 10))
                File(outDir, "phone-chats-history-${if (d) "dark" else "light"}.png").outputStream()
                    .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
            }
        }
    }
}
