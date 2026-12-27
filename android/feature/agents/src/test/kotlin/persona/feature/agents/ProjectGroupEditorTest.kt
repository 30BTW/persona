package persona.feature.agents

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.runCurrent
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.ProjectGroupCatalog
import persona.core.contracts.api.ProjectGroupChange
import persona.core.contracts.api.WorktreeManagement
import persona.feature.agents.FakeWorktrees.Companion.machine
import persona.feature.agents.FakeWorktrees.Companion.rows
import persona.feature.agents.FakeWorktrees.Companion.target

internal class GroupHost : WorktreeManagement by FakeWorktrees() {
    val mobile = ProjectGroupCatalog.Group("mobile", "Mobile", "Design / Mobile", true, 1)
    val first = ProjectGroupCatalog.Group("docs", "Notes", "Notes", true, 0)
    val second = first.copy(id = "other")
    val design = ProjectGroupCatalog.Group("design", "Design", "Design", false, 0)
    val app = ProjectGroupCatalog.Project("repo", "Calendar", "/code/calendar", mobile.id)
    val book = ProjectGroupCatalog.Project("book", "Journal", "/code/journal")
    val catalog = ProjectGroupCatalog("v1", listOf(design, mobile, first, second), listOf(app, book))
    val requests = mutableListOf<ProjectGroupChange?>()
    var answer: suspend (ProjectGroupChange?) -> ProjectGroupCatalog = { catalog }

    override suspend fun projectGroups(machineId: String, workspaceId: String, change: ProjectGroupChange?): ProjectGroupCatalog {
        assertEquals(machine.id, machineId)
        assertEquals(target.workspaceId, workspaceId)
        requests += change
        return answer(change)
    }
}

@OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
class ProjectGroupEditorTest {
    private val api = GroupHost()
    private var gate = WorktreeGates.resolve(target, rows, listOf(machine), WorktreeAccess.Full)

    @Test fun formUsesHostOrderCountsAndExactIdsEvenForDuplicatePaths() {
        val labels = groupLabels(api.catalog.groups, " · ")
        assertEquals(listOf("Design", "Design / Mobile", "1 · Notes", "2 · Notes"), labels.values.toList())
        val draft = ProjectGroupDraft(projectId = api.app.id)
        fun change(value: ProjectGroupDraft) = value.change(api.catalog)
        assertNull(change(draft))
        assertNull(change(draft.copy(destination = GroupDestination.Named("gone"))))
        assertNull(change(draft.copy(destination = GroupDestination.Named(api.mobile.id))))
        assertEquals(ProjectGroupChange.Move("v1", "repo", "other"), change(draft.copy(destination = GroupDestination.Named(api.second.id))))
        assertEquals(ProjectGroupChange.Ungroup("v1", "repo"), change(draft.copy(destination = GroupDestination.Ungrouped)))
        assertNull(change(draft.select(api.book).copy(destination = GroupDestination.Ungrouped)))
        val make = draft.copy(mode = GroupEdit.Create, createName = " Leaf ")
        assertEquals(ProjectGroupChange.Create("v1", "Leaf", null), change(make))
        assertEquals(ProjectGroupChange.Create("v1", "Leaf", "design"), change(make.copy(parentId = "design")))
        assertNull(change(make.copy(parentId = "gone")))
        val rename = draft.copy(mode = GroupEdit.Rename).select(api.mobile)
        assertNull(change(rename))
        assertEquals(ProjectGroupChange.Rename("v1", "mobile", "Phone"), change(rename.copy(renameName = "Phone")))
        assertNull(change(draft.copy(mode = GroupEdit.Delete).select(api.design)))
    }

    @Test fun aLostWriteLocksTheDraftUntilAnExplicitReadAndNeverReplaysTheConfirmation() = runTest {
        var changed = 0
        val editor = ProjectGroupEditor(api, target, this, { gate }) { changed++ }
        editor.refresh()
        runCurrent()
        assertEquals("repo", editor.state.value.draft.projectId)
        val draft = editor.state.value.draft.copy(mode = GroupEdit.Rename, renameName = "Phone")
        editor.update(draft)
        val pending = CompletableDeferred<ProjectGroupCatalog>()
        api.answer = { pending.await() }
        val first = requireNotNull(editor.state.value.change)
        editor.confirm(first)
        assertTrue(editor.state.value.busy)
        editor.confirm(first)
        editor.refresh()
        runCurrent()
        pending.completeExceptionally(IllegalStateException("connection lost"))
        runCurrent()
        assertNotNull(editor.state.value.error)
        assertNull(editor.state.value.change)
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null, first), api.requests)
        assertEquals(0, changed)

        api.answer = { api.catalog.copy(revision = "v2") }
        editor.refresh()
        runCurrent()
        assertEquals(draft, editor.state.value.draft)
        val next = ProjectGroupChange.Rename("v2", "mobile", "Phone")
        assertEquals(next, editor.state.value.change)
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null, first, null), api.requests)
        editor.confirm(next)
        runCurrent()
        assertEquals(2, changed)
        assertEquals(next, api.requests.last())
        assertTrue(editor.state.value.saved)
    }

    @Test fun anUnavailableTargetOrADifferentConfirmationCannotEdit() = runTest {
        val editor = ProjectGroupEditor(api, target, this, { gate }) {}
        editor.refresh()
        runCurrent()
        editor.update(editor.state.value.draft.copy(mode = GroupEdit.Delete))
        val first = requireNotNull(editor.state.value.change)
        editor.update(editor.state.value.draft.select(api.second))
        editor.confirm(first)
        runCurrent()
        assertEquals(listOf(null), api.requests)
        gate = WorktreeGates.resolve(target, rows, listOf(machine), WorktreeAccess.ReadOnly)
        editor.confirm(requireNotNull(editor.state.value.change))
        runCurrent()
        assertNull(editor.state.value.change)
        assertNotNull(editor.state.value.error)
        assertEquals(listOf(null), api.requests)
    }
}
