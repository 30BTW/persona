package persona.android.di

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.GroupKeys
import persona.core.contracts.InboxChainEntry
import persona.core.contracts.InboxChainLink
import persona.core.contracts.InboxEventFields
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxHandling
import persona.core.contracts.InboxLinkedTask
import persona.core.contracts.Session
import persona.core.contracts.api.InboxParentRef
import persona.core.domain.inbox.InboxInteraction
import persona.core.domain.inbox.InboxItem
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentSession
import persona.core.inbox.InboxAgent
import persona.core.inbox.InboxLineAncestor
import persona.core.inbox.InboxLineage
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot

class InboxSnapshotGroupTranslationTest {
    private val groupNamespace = "g1a2b3c4d"
    private val peerNamespace = "g9f8e7d6c"

    private fun sampleRecord(
        id: String = "item-1",
        machineId: String = "peer-one",
        sessionId: String = "session-1",
        folder: String? = "work/alerts",
    ) = InboxRecord(
        item = InboxItem(
            id = id,
            title = "Sample subject",
            folder = folder,
            folderBy = InboxFolderBy.USER,
        ),
        agent = InboxAgent(state = "ready", machineId = machineId, sessionId = sessionId),
        event = InboxEventFields(
            handling = InboxHandling(
                owner = "manager",
                state = "agent",
                machineId = machineId,
                sessionId = sessionId,
            ),
            chain = listOf(
                InboxChainEntry(
                    kind = "session",
                    link = InboxChainLink(type = "session", machineId = machineId, sessionId = sessionId),
                ),
                InboxChainEntry(
                    kind = "note",
                    link = InboxChainLink(type = "external", machineId = machineId, sessionId = sessionId),
                ),
            ),
            linkedTasks = listOf(
                InboxLinkedTask(
                    id = "task-1",
                    title = "Follow up",
                    leaderMachineId = machineId,
                ),
            ),
            folder = folder,
            folderBy = InboxFolderBy.USER,
        ),
    )

    /**
     * Models the real production InboxSnapshot produced by RealInboxRepository:
     * - [records] come from the selected group's local transport with plain machine IDs.
     * - [interactions], [sessions], [machines], and [mutes] come from merged multi-hub services,
     *   containing plain primary-group entries alongside already-namespaced non-primary entries.
     */
    private fun mixedProductionSnapshot() = InboxSnapshot(
        records = listOf(sampleRecord()),
        interactions = listOf(
            InboxInteraction(
                id = "card-primary",
                machineId = "peer-one",
                sessionId = "session-primary",
                sessionTitle = "Primary thread",
                title = "Primary approval",
                kind = "question",
            ),
            InboxInteraction(
                id = "card-selected~$groupNamespace",
                machineId = "peer-one~$groupNamespace",
                sessionId = "session-selected",
                sessionTitle = "Selected group thread",
                title = "Selected approval",
                kind = "plan",
            ),
            InboxInteraction(
                id = "card-peer~$peerNamespace",
                machineId = "peer-two~$peerNamespace",
                sessionId = "session-peer",
                sessionTitle = "Other group thread",
                title = "Other approval",
                kind = "permission",
            ),
        ),
        sessions = listOf(
            AgentSession(
                session = Session(
                    machineId = "peer-one",
                    sessionId = "session-primary",
                    title = "Primary thread",
                    cwd = "/work/space-a",
                    parentMachineId = "peer-two",
                    foldedUnderMachineId = "peer-three",
                ),
            ),
            AgentSession(
                session = Session(
                    machineId = "peer-one~$groupNamespace",
                    sessionId = "session-selected",
                    title = "Selected group thread",
                    cwd = "/work/space-b",
                    parentMachineId = "peer-two~$groupNamespace",
                    foldedUnderMachineId = "peer-three~$groupNamespace",
                ),
            ),
            AgentSession(
                session = Session(
                    machineId = "peer-two~$peerNamespace",
                    sessionId = "session-peer",
                    title = "Other group thread",
                    cwd = "/work/space-c",
                    parentMachineId = "peer-three~$peerNamespace",
                ),
            ),
        ),
        machines = mapOf(
            "peer-one" to "Primary Label",
            "peer-one~$groupNamespace" to "Selected Label",
            "peer-two~$peerNamespace" to "Other Label",
        ),
        mutes = AgentPreferences(
            spaces = listOf(
                "peer-one/space-a",
                "peer-one~$groupNamespace/space-b",
                "peer-two~$peerNamespace/space-c",
            ),
            sessions = listOf(
                "peer-one/session-primary",
                "peer-one~$groupNamespace/session-selected",
                "peer-two~$peerNamespace/session-peer",
            ),
            allowed = setOf(
                "peer-one/session-open",
                "peer-one~$groupNamespace/session-open",
                "peer-two~$peerNamespace/session-open",
            ),
        ),
    )

    @Test
    fun nonPrimaryGroupTranslatesLocalRecordsAndPreservesMergedFieldsVerbatim() {
        val original = mixedProductionSnapshot()
        val names = GroupNames(groupNamespace)
        val translated = original.forGroup(names)

        // Selected group's local records are translated into the selected group's namespace.
        val record = translated.records.single()
        assertEquals("peer-one~$groupNamespace", record.agent?.machineId)
        assertEquals("peer-one~$groupNamespace", record.event.handling?.machineId)
        assertEquals("peer-one~$groupNamespace", record.event.chain[0].link?.machineId)
        assertEquals("peer-one", record.event.chain[1].link?.machineId)
        assertEquals("peer-one~$groupNamespace", record.event.linkedTasks.single().leaderMachineId)
        assertEquals("work/alerts", record.item.folder)
        assertEquals(InboxFolderBy.USER, record.item.folderBy)

        // Merged interactions keep primary-group plain entries plain and peer-group entries intact.
        assertEquals(original.interactions, translated.interactions)
        assertNull(GroupKeys.namespaceOf(translated.interactions[0].machineId))
        assertEquals("card-primary", translated.interactions[0].id)
        assertEquals("peer-one", translated.interactions[0].machineId)
        assertEquals("peer-one/session-primary", translated.interactions[0].sessionKey)
        assertEquals(groupNamespace, GroupKeys.namespaceOf(translated.interactions[1].machineId))
        assertEquals(peerNamespace, GroupKeys.namespaceOf(translated.interactions[2].machineId))

        // Merged sessions keep primary plain IDs and non-primary suffixed IDs untouched.
        assertEquals(original.sessions, translated.sessions)
        assertEquals("peer-one", translated.sessions[0].session.machineId)
        assertEquals("peer-two", translated.sessions[0].session.parentMachineId)
        assertEquals("peer-three", translated.sessions[0].session.foldedUnderMachineId)
        assertEquals("peer-one~$groupNamespace", translated.sessions[1].session.machineId)
        assertEquals("peer-two~$peerNamespace", translated.sessions[2].session.machineId)

        // Merged machines keep both primary plain key and same-named selected-group key without collision.
        assertEquals(original.machines, translated.machines)
        assertEquals("Primary Label", translated.machines["peer-one"])
        assertEquals("Selected Label", translated.machines["peer-one~$groupNamespace"])
        assertEquals("Other Label", translated.machines["peer-two~$peerNamespace"])

        // Merged mutes keep primary plain paths and non-primary suffixed paths isolated.
        assertEquals(original.mutes, translated.mutes)
        assertTrue(translated.mutes.mutes(translated.sessions[0]))
        assertTrue(translated.mutes.mutes(translated.sessions[1]))
        assertTrue(translated.mutes.mutes(translated.sessions[2]))
        assertFalse(
            translated.mutes.mutes(
                AgentSession(Session(machineId = "peer-one~$groupNamespace", sessionId = "session-primary")),
            ),
        )
    }

    @Test
    fun primaryGroupAndBlankNamespaceKeepSnapshotAndRecordsUnchanged() {
        val original = mixedProductionSnapshot()
        val record = sampleRecord()

        assertEquals(original, original.forGroup(GroupNames(null)))
        assertEquals(original, original.forGroup(GroupNames("")))
        assertEquals(original, original.forGroup(GroupNames("   ")))

        assertEquals(record, record.forGroup(GroupNames(null)))
        assertEquals(record, record.forGroup(GroupNames("")))
        assertEquals(record, record.forGroup(GroupNames("   ")))
    }

    @Test
    fun emptyCollectionsRemainEmptyForNonPrimaryGroup() {
        val empty = InboxSnapshot()
        val translated = empty.forGroup(GroupNames(groupNamespace))

        assertEquals(empty, translated)
        assertTrue(translated.records.isEmpty())
        assertTrue(translated.interactions.isEmpty())
        assertTrue(translated.sessions.isEmpty())
        assertTrue(translated.machines.isEmpty())
        assertTrue(translated.mutes.spaces.isEmpty())
        assertTrue(translated.mutes.sessions.isEmpty())
        assertTrue(translated.mutes.allowed.isEmpty())
    }

    @Test
    fun recordAndSnapshotTranslationIsIdempotentWithoutDoublePrefix() {
        val names = GroupNames(groupNamespace)
        val once = mixedProductionSnapshot().forGroup(names)
        val twice = once.forGroup(names)

        assertEquals(once, twice)
        assertFalse(twice.records.single().agent!!.machineId!!.endsWith("~$groupNamespace~$groupNamespace"))

        // Single-record paths (item, doneHistory, moveInboxItemFolder) preserve existing suffixes.
        val alreadySelected = sampleRecord(id = "item-1", machineId = "peer-one~$groupNamespace")
        val alreadyPeer = sampleRecord(id = "item-2", machineId = "peer-two~$peerNamespace")
        val plainLocal = sampleRecord(id = "item-3", machineId = "peer-three")

        val normalizedSelected = alreadySelected.forGroup(names)
        val normalizedPeer = alreadyPeer.forGroup(names)
        val normalizedLocal = plainLocal.forGroup(names)

        assertEquals("peer-one~$groupNamespace", normalizedSelected.agent?.machineId)
        assertEquals("peer-one~$groupNamespace", normalizedSelected.event.handling?.machineId)
        assertEquals("peer-one~$groupNamespace", normalizedSelected.event.chain[0].link?.machineId)
        assertEquals("peer-one~$groupNamespace", normalizedSelected.event.linkedTasks.single().leaderMachineId)

        assertEquals("peer-two~$peerNamespace", normalizedPeer.agent?.machineId)
        assertEquals("peer-two~$peerNamespace", normalizedPeer.event.handling?.machineId)
        assertEquals("peer-two~$peerNamespace", normalizedPeer.event.chain[0].link?.machineId)
        assertEquals("peer-two~$peerNamespace", normalizedPeer.event.linkedTasks.single().leaderMachineId)

        assertEquals("peer-three~$groupNamespace", normalizedLocal.agent?.machineId)
        assertEquals("peer-three~$groupNamespace", normalizedLocal.event.handling?.machineId)
        assertEquals("peer-three~$groupNamespace", normalizedLocal.event.chain[0].link?.machineId)
        assertEquals("peer-three~$groupNamespace", normalizedLocal.event.linkedTasks.single().leaderMachineId)
    }

    @Test
    fun inboxLineageTranslatesSessionRefsAndNestedRecordsIdempotently() {
        val names = GroupNames(groupNamespace)
        val lineage = InboxLineage(
            node = InboxParentRef(kind = "session", id = "peer-one/session-1"),
            item = sampleRecord(id = "item-1", machineId = "peer-one", sessionId = "session-1"),
            ancestors = listOf(
                InboxLineAncestor(
                    parent = InboxParentRef(kind = "session", id = "peer-two/session-2"),
                    item = null,
                ),
                InboxLineAncestor(
                    parent = InboxParentRef(kind = "session", id = "peer-two~$peerNamespace/session-peer"),
                    item = null,
                ),
                InboxLineAncestor(
                    parent = InboxParentRef(kind = "todo", id = "todo-1"),
                    item = null,
                ),
                InboxLineAncestor(
                    parent = InboxParentRef(kind = "inbox", id = "item-0"),
                    item = sampleRecord(id = "item-0", machineId = "peer-three", sessionId = "session-0"),
                ),
            ),
            children = listOf(
                sampleRecord(id = "item-2", machineId = "peer-one", sessionId = "session-3"),
            ),
        )

        val translated = lineage.forGroup(names)
        assertEquals("peer-one~$groupNamespace/session-1", translated.node.id)
        assertEquals("peer-one~$groupNamespace", translated.item?.agent?.machineId)
        assertEquals("peer-two~$groupNamespace/session-2", translated.ancestors[0].parent.id)
        assertEquals("peer-two~$peerNamespace/session-peer", translated.ancestors[1].parent.id)
        assertEquals("todo-1", translated.ancestors[2].parent.id)
        assertEquals("item-0", translated.ancestors[3].parent.id)
        assertEquals("peer-three~$groupNamespace", translated.ancestors[3].item?.agent?.machineId)
        assertEquals("peer-one~$groupNamespace", translated.children.single().agent?.machineId)

        assertEquals(translated, translated.forGroup(names))
        assertEquals(lineage, lineage.forGroup(GroupNames(null)))
        assertEquals(lineage, lineage.forGroup(GroupNames("")))
        assertEquals(lineage, lineage.forGroup(GroupNames("   ")))
    }
}
