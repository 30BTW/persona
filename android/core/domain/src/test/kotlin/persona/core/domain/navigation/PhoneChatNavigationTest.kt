package persona.core.domain.navigation

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey

class PhoneChatNavigationTest {
    private fun assistantSession(
        id: String,
        machine: String = "box",
        manager: String? = "assistant",
        archived: Boolean = false,
        deleted: Boolean = false,
        unlisted: Boolean = false,
        space: String? = null,
    ) = Session(
        machineId = machine,
        sessionId = id,
        title = id,
        manager = manager,
        status = "idle",
        assistant = true,
        archived = archived,
        deleted = deleted,
        unlisted = unlisted,
        space = space,
    )

    @Test
    fun inheritedOrderAllowsFourAndPreservesUnavailableSlots() {
        val original = listOf("inbox", "absent", "kb", "routines", "future")
        val available = setOf("inbox", "kb", "agents", "routines", "home")
        var bar = PhoneBarOrder.create(original, available = available, messages = false)
        assertEquals(listOf("inbox", "kb", "routines"), bar.visible)

        bar = bar.placed("agents", 1)!!
        assertEquals(listOf("inbox", "absent", "agents", "kb", "future", "routines"), bar.all)
        assertEquals(listOf("inbox", "agents", "kb", "routines"), bar.visible)

        // Bar is at capacity (4): adding a fifth destination is refused.
        assertNull(bar.placed("home", 1))
        assertNull(bar.placed("absent", 1))

        // Reordering within the 4 visible slots succeeds.
        bar = bar.placed("routines", 0)!!
        assertEquals(listOf("routines", "inbox", "agents", "kb"), bar.visible)

        // Removing an item keeps unavailable entries in their original order.
        bar = bar.placed("agents", null)!!
        assertEquals(listOf("routines", "inbox", "kb"), bar.visible)
        assertEquals(listOf("absent", "future"), bar.all.filterNot { it in bar.available })

        // Explicit empty order stays empty.
        assertTrue(PhoneBarOrder.create(emptyList(), available = available, messages = false).visible.isEmpty())
    }

    @Test
    fun fixedEndsAndMessagesRespectSeparatePlacement() {
        val available = setOf("messages", "inbox", "agents", "kb", "routines", "home")
        var bar = PhoneBarOrder.create(
            listOf("assistant", "more", "inbox", "inbox", "kb", "routines", "home"),
            available = available,
            messages = true,
        )
        assertEquals(listOf("messages", "inbox", "kb", "routines"), bar.visible)
        assertNull(bar.placed("messages", null))
        assertNull(bar.placed("more", 0))
        assertNull(bar.placed("assistant", null))

        bar = bar.placed("kb", null)!!
        assertEquals(listOf("messages", "inbox", "routines", "home"), bar.visible)

        val withoutMessages = PhoneBarOrder.create(bar.all, available = available - "messages", messages = false)
        assertEquals(listOf("inbox", "routines", "home"), withoutMessages.visible)
    }

    @Test
    fun gridAndStripHaveDistinctDropRegionsInLtrAndRtl() {
        for (width in listOf(320f, 375f, 402f, 440f)) {
            val stripTop = 580f
            val stripBottom = 634f
            val cell = width / 6f
            fun slot(x: Float, y: Float = 600f, rtl: Boolean = false) = PhoneBarOrder.slotAt(
                x = x,
                y = y,
                stripLeft = 0f,
                stripTop = stripTop,
                stripRight = width,
                stripBottom = stripBottom,
                snapDistance = 48f,
                cellWidth = cell,
                others = 3,
                rtl = rtl,
            )
            assertEquals(0, slot(0f))
            assertEquals(3, slot(width))
            assertEquals(0, slot(width, rtl = true))
            assertEquals(3, slot(0f, rtl = true))
            assertNull(slot(width / 2f, y = 340f))
            assertNotNull(slot(width / 2f, y = stripTop - 8f))
        }
    }

    @Test
    fun choiceSerializationAndScopeIsolation() {
        val key = SessionKey("box", "chat-1")
        assertEquals(PhoneChatChoice.Main, PhoneChatChoice.parse(null))
        assertEquals(PhoneChatChoice.Starter, PhoneChatChoice.parse(""))
        assertEquals(PhoneChatChoice.Conversation(key), PhoneChatChoice.parse(key.path))
        assertNull(PhoneChatChoice.Main.serialize())
        assertEquals("", PhoneChatChoice.Starter.serialize())
        assertEquals("box/chat-1", PhoneChatChoice.Conversation(key).serialize())

        val first = PhoneChatScope("pair-1", "assistant")
        val secondAssistant = PhoneChatScope("pair-1", "assistant-2")
        val replacedPairing = PhoneChatScope("pair-2", "assistant")
        assertTrue(first.choiceKey != secondAssistant.choiceKey)
        assertTrue(first.choiceKey != replacedPairing.choiceKey)
        assertTrue(first.barKey != secondAssistant.barKey)
        assertTrue(first.barKey != replacedPairing.barKey)
    }

    @Test
    fun reconcileNeverFallsBackOnPartialListAndAlwaysRespectsExplicitOpen() {
        val main = SessionKey("box", "main")
        val ordinary = SessionKey("box", "ordinary")
        val archivedRow = assistantSession("ordinary", archived = true)
        val liveRow = assistantSession("ordinary")
        val otherAssistantRow = assistantSession("other", manager = "second")

        // Partial list (row == null) must NOT fall back to Main Chat.
        assertEquals(
            PhoneChatReconcile.Keep,
            PhoneChatResumptionRules.reconcile(
                current = ordinary,
                restoring = ordinary,
                awaitingRow = null,
                mainSession = main,
                row = null,
                confirmedDeletedOrMissing = false,
                activeAssistant = "assistant",
            ),
        )

        // Confirmed archived row triggers fallback when restoring.
        assertEquals(
            PhoneChatReconcile.FallbackToMain,
            PhoneChatResumptionRules.reconcile(
                current = ordinary,
                restoring = ordinary,
                awaitingRow = null,
                mainSession = main,
                row = archivedRow,
                confirmedDeletedOrMissing = false,
                activeAssistant = "assistant",
            ),
        )

        // Explicit direct open (awaitingRow) waits for its row, persists when accepted, and never falls back.
        assertEquals(
            PhoneChatReconcile.Keep,
            PhoneChatResumptionRules.reconcile(
                current = ordinary,
                restoring = null,
                awaitingRow = ordinary,
                mainSession = main,
                row = null,
                confirmedDeletedOrMissing = false,
                activeAssistant = "assistant",
            ),
        )
        assertEquals(
            PhoneChatReconcile.Persist(PhoneChatChoice.Conversation(ordinary)),
            PhoneChatResumptionRules.reconcile(
                current = ordinary,
                restoring = null,
                awaitingRow = ordinary,
                mainSession = main,
                row = liveRow,
                confirmedDeletedOrMissing = false,
                activeAssistant = "assistant",
            ),
        )

        // Another assistant's session is never persisted under the active assistant.
        assertFalse(PhoneChatResumptionRules.accepts(otherAssistantRow, activeAssistant = "assistant"))
        assertEquals(
            PhoneChatReconcile.Keep,
            PhoneChatResumptionRules.reconcile(
                current = otherAssistantRow.key,
                restoring = null,
                awaitingRow = otherAssistantRow.key,
                mainSession = main,
                row = otherAssistantRow,
                confirmedDeletedOrMissing = false,
                activeAssistant = "assistant",
            ),
        )
    }
}
