package persona.android.ui

import kotlinx.coroutines.test.runTest
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ExtensionConversationAccess
import persona.core.contracts.api.ExtensionConversationOrigin
import persona.core.contracts.api.ExtensionConversationVisit
import persona.core.contracts.generated.ExtensionConversationIntent
import persona.core.contracts.generated.ExtensionConversationScopeID
import persona.core.contracts.generated.ExtensionWorkspaceObjectRef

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
    private val legacy = Hello(features = listOf("extension_ui_stream_v1", "sessions_lookup"))
    private val capable = legacy.copy(features = legacy.features + "extension_ui_conversation_v1")
    private val actions = ExtensionConversationActions(sendDraft = { _, _ -> ExtensionConversationBinding.Active(bound) })

    @Test fun theShellWithoutBindingRpcDoesNotAdvertiseConversationPresentations() = runTest {
        val host = ExtensionConversationPresenter(scope = this).host
        assertTrue(host.presentations.isEmpty())
        assertNull(host.negotiatedFor(capable))
        assertNull(ExtensionConversationPresenter(scope = this, actions = actions).host.negotiatedFor(capable))
    }

    @Test fun aWiredHostOnlyAdvertisesToHubsThatAnnounceConversations() = runTest {
        val presenter = ExtensionConversationPresenter(scope = this, resolveBinding = { ExtensionConversationBinding.Unbound() })
        assertNull(presenter.host.negotiatedFor(capable))
        presenter.setActions(actions)
        assertNull(presenter.host.negotiatedFor(legacy))
        val host = requireNotNull(presenter.host.negotiatedFor(capable))
        val access = ExtensionConversationAccess(visit.origin, host) { true }
        assertEquals(listOf("adaptive", "panel", "sheet"), access.presentations("example", "home"))
        presenter.setActions(ExtensionConversationActions())
        assertNull(access.presentations("example", "home"))
    }

    @Test fun onlyTheVerifiedKeyOnTheOriginatingGroupOpensAnAssistant() = runTest {
        val namespace = "g00000001"
        val local = SessionKey("machine~g00000001", "session")
        assertEquals(local, verifiedExtensionConversationKey(visit, bound, namespace, "default") {
            assertEquals(local, it.key)
            row.copy(machineId = it.machineId)
        })
        assertNull(verifiedExtensionConversationKey(visit, bound, namespace, "default") { row })
        assertEquals("unsent", visit.draft)
    }

    @Test fun anUnstampedRowBelongsOnlyToTheVerifiedDefaultManager() = runTest {
        assertEquals(bound, verifiedExtensionConversationKey(visit, bound, null, "manager") { row.copy(manager = null) })
    }

    @Test fun aSpaceNeedsIndependentHostEvidenceAndExactOwnership() = runTest {
        val target = row.copy(space = "one", spaceId = "desk")
        val proof = ExtensionSpace("one")
        assertEquals(bound, verifiedExtensionConversationKey(visit, bound, null, "default", proof) { target })
        assertEquals(bound, verifiedExtensionConversationKey(visit, bound, null, "default", proof) { target.copy(spaceId = null) })
        assertEquals(bound, verifiedExtensionConversationKey(visit, bound, null, "default", proof) { target.copy(spaceId = "other") })
        assertNull(verifiedExtensionConversationKey(visit, bound, null, "default", ExtensionSpace("desk")) { target })
        assertNull(verifiedExtensionConversationKey(visit, bound, null, "default") { target })
        for (wrong in listOf(row, target.copy(space = null), target.copy(space = "two", spaceId = "one"),
            target.copy(deleted = true), target.copy(archived = true), target.copy(machineId = ""),
            target.copy(assistant = false), target.copy(manager = "other"), target.copy(sessionId = "other"))) {
            assertNull(verifiedExtensionConversationKey(visit, bound, null, "default", proof) { wrong })
        }
        assertNull(verifiedExtensionConversationKey(visit, bound, "g00000001", "default", proof) { target })
    }

    @Test fun mismatchedOrMissingRowsAndRetiredLookupsNeverNavigate() = runTest {
        for (candidate in listOf(null, row.copy(machineId = "other"), row.copy(sessionId = "other"),
            row.copy(deleted = true), row.copy(space = "private"), row.copy(assistant = false), row.copy(manager = null), row.copy(manager = "other"))) {
            assertNull(verifiedExtensionConversationKey(visit, bound, null, "default") { candidate })
        }
        for (invalid in listOf(SessionKey("", "s"), SessionKey("m", " "), SessionKey("m~g00000002", "s"))) {
            assertNull(verifiedExtensionConversationKey(visit, invalid, null, "default") { error("unexpected lookup") })
        }
        assertNull(verifiedExtensionConversationKey(visit, bound, null, "default") { active = false; row })
        assertNull(verifiedExtensionConversationKey(visit, bound, null, "default") { error("stale lookup") })
    }
}
