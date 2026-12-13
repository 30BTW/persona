package persona.android.ui

import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ExtensionConversationOrigin
import persona.core.contracts.api.ExtensionConversationVisit
import persona.core.contracts.generated.ExtensionConversationIntent
import persona.core.contracts.generated.ExtensionConversationScopeID
import persona.core.contracts.generated.ExtensionWorkspaceObjectRef
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind

class ExtensionConversationTest {
    private var active = true
    private val visit = object : ExtensionConversationVisit {
        override val origin = ExtensionConversationOrigin("owner", "manager", "example", "home")
        override val intent = ExtensionConversationIntent(ExtensionConversationScopeID("item"), ExtensionWorkspaceObjectRef("obj_abcd"))
        override var draft = "unsent"
        override fun isCurrent() = active
        override fun dismiss() { active = false }
        override suspend fun openBoundSession() = error("no recursive routing")
    }
    private val bound = SessionKey("machine", "session")
    private val row = Session("machine", "session", assistant = true, manager = "manager")

    @Test fun onlyTheVerifiedKeyOnTheOriginatingGroupOpensAnAssistant() = runTest {
        val routes = mutableListOf<ChatRoute>()
        val namespace = "g00000001"
        assertTrue(openExtensionConversation(visit, bound, namespace, "default", {
            assertEquals(SessionKey("machine~g00000001", "session"), it.key)
            row.copy(machineId = it.machineId)
        }, routes::add))
        assertEquals(listOf(ChatRoute("machine~g00000001", "session", ConversationKind.Assistant)), routes)
        assertEquals("unsent", visit.draft)
    }

    @Test fun anUnstampedRowBelongsOnlyToTheVerifiedDefaultManager() = runTest {
        val routes = mutableListOf<ChatRoute>()
        assertTrue(openExtensionConversation(visit, bound, null, "manager", { row.copy(manager = null) }, routes::add))
        assertEquals(ChatRoute("machine", "session", ConversationKind.Assistant), routes.single())
    }

    @Test fun mismatchedOrMissingRowsAndRetiredLookupsNeverNavigate() = runTest {
        for (candidate in listOf(null, row.copy(machineId = "other"), row.copy(sessionId = "other"),
            row.copy(deleted = true), row.copy(space = "private"), row.copy(assistant = false), row.copy(manager = null), row.copy(manager = "other"))) {
            assertFalse(openExtensionConversation(visit, bound, null, "default", { candidate }) { fail() })
        }
        for (invalid in listOf(SessionKey("", "s"), SessionKey("m", " "), SessionKey("m~g00000002", "s"))) {
            assertFalse(openExtensionConversation(visit, invalid, null, "default", { error("unexpected lookup") }) { fail() })
        }
        assertFalse(openExtensionConversation(visit, bound, null, "default", { active = false; row }) { fail() })
        assertFalse(openExtensionConversation(visit, bound, null, "default", { error("stale lookup") }) { fail() })
    }
}
