package persona.feature.inbox

import java.util.Locale
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderBy
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolderSettingsPatch
import persona.core.contracts.InboxFolderState
import persona.core.contracts.InboxFolders
import persona.core.contracts.api.InboxEntry
import persona.core.contracts.api.ManagerPins
import persona.core.domain.inbox.InboxItem
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot
import persona.core.inbox.LarkConversation
import persona.core.inbox.LarkPart
import persona.core.inbox.ReplyDraft
import persona.core.inbox.ReplyRequest
import persona.core.inbox.ReplyTarget
import kotlin.coroutines.coroutineContext

@OptIn(ExperimentalCoroutinesApi::class)
class InboxFoldersModelTest {
    private class FakeFoldersRepo : InboxRepository {
        override val entries = MutableStateFlow(emptyList<InboxEntry>())
        override val snapshot = MutableStateFlow(InboxSnapshot())
        override suspend fun refresh() = Unit
        override fun conversation(feedId: String, startPosition: Long?) = flowOf(LarkConversation())
        override suspend fun loadOlder(feedId: String) = Unit
        override suspend fun refreshConversation(feedId: String) = Unit
        override suspend fun setDone(itemId: String, done: Boolean) = Unit
        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
        override suspend fun downloadFile(file: LarkPart.File): String = ""

        var loadCount = 0
        var lastPinnedManager: String? = null
        var foldersHandler: suspend (String?) -> InboxFolderState? = {
            InboxFolderState(
                enabled = false,
                rules = "Existing rule",
                folders = listOf(InboxFolder("work/ci", 5, 2)),
            )
        }
        var updateHandler: suspend (InboxFolderSettingsPatch, String?) -> InboxFolderState = { patch, _ ->
            InboxFolderState(enabled = patch.enabled ?: false, rules = patch.rules.orEmpty(), folders = emptyList())
        }
        var moveHandler: suspend (InboxRecord, InboxFolderMove) -> InboxRecord = { record, move ->
            val (folder, by) = when (move) {
                is InboxFolderMove.Set -> InboxFolders.normalizeFolder(move.path) to InboxFolderBy.USER
                InboxFolderMove.Unfiled -> "" to InboxFolderBy.USER
                InboxFolderMove.LetAiDecide -> null to null
            }
            record.copy(item = record.item.copy(folder = folder, folderBy = by))
        }

        override suspend fun inboxFolders(manager: String?): InboxFolderState? {
            loadCount++
            lastPinnedManager = coroutineContext[ManagerPins]?.manager(listOf("inbox", "folders"))
            return foldersHandler(manager)
        }

        override suspend fun updateInboxFolders(patch: InboxFolderSettingsPatch, manager: String?): InboxFolderState {
            lastPinnedManager = coroutineContext[ManagerPins]?.manager(listOf("inbox", "folders"))
            return updateHandler(patch, manager)
        }

        override suspend fun moveInboxItemFolder(record: InboxRecord, move: InboxFolderMove): InboxRecord {
            lastPinnedManager = coroutineContext[ManagerPins]?.manager(listOf("inbox", record.hubItemId, "folder"))
            return moveHandler(record, move)
        }
    }

    private fun record(id: String, folder: String? = null, folderBy: String? = null) = InboxRecord(
        item = InboxItem(id = id, title = "Item $id", folder = folder, folderBy = folderBy),
        source = "lark",
    )

    @Test fun controllerLoadsSavesDegradesOn404AndRetriesTransientFailures() = runTest(StandardTestDispatcher()) {
        val repo = FakeFoldersRepo()
        val controller = InboxFoldersController(repo)

        controller.load(null)
        assertTrue(controller.supported)
        assertTrue(controller.loaded)
        assertFalse(controller.enabled)
        assertEquals("Existing rule", controller.rules)
        assertFalse(controller.isVisible(hasFiledItems = false))
        assertTrue(controller.isVisible(hasFiledItems = true))
        assertEquals("", controller.effectiveFolder("work", hasFiledItems = false))

        val saved = controller.updateSettings(null, enabled = true, rules = "Build alerts go to work/builds")
        assertTrue(saved.isSuccess)
        assertTrue(controller.enabled)
        assertEquals("Build alerts go to work/builds", controller.rules)
        assertTrue(controller.isVisible(hasFiledItems = false))
        assertEquals("work", controller.effectiveFolder("work", hasFiledItems = false))

        // Scope switch resets state and old hub returning null disables cleanly without error
        repo.foldersHandler = { null }
        controller.load("assistant-old")
        assertFalse(controller.supported)
        assertTrue(controller.loaded)
        assertFalse(controller.loadFailed)
        assertFalse(controller.isVisible(hasFiledItems = true))
        assertEquals("", controller.effectiveFolder("work", hasFiledItems = true))

        val countBefore = repo.loadCount
        controller.load("assistant-old")
        assertEquals(countBefore, repo.loadCount)

        // Transient 503 retries on next load
        var attempts = 0
        repo.foldersHandler = {
            attempts++
            if (attempts == 1) throw HubFailure(HubError.Protocol, status = 503, message = "Unavailable")
            InboxFolderState(enabled = true, rules = "Recovered", folders = emptyList())
        }
        controller.load("assistant-retry")
        assertTrue(controller.supported)
        assertFalse(controller.loaded)
        assertTrue(controller.loadFailed)

        controller.load("assistant-retry")
        assertTrue(controller.loaded)
        assertFalse(controller.loadFailed)
        assertTrue(controller.enabled)
        assertEquals("Recovered", controller.rules)
    }

    @Test fun staleLoadResponseCannotOverwriteNewerSettingsSave() = runTest(StandardTestDispatcher()) {
        val repo = FakeFoldersRepo()
        val slowLoad = CompletableDeferred<InboxFolderState>()
        repo.foldersHandler = { slowLoad.await() }
        val controller = InboxFoldersController(repo)

        val loadJob = async { controller.load(null) }
        testScheduler.runCurrent()

        val saveResult = controller.updateSettings(null, enabled = true, rules = "Fresh rule")
        assertTrue(saveResult.isSuccess)
        assertTrue(controller.enabled)
        assertEquals("Fresh rule", controller.rules)

        slowLoad.complete(InboxFolderState(enabled = false, rules = "Stale rule", folders = emptyList()))
        loadJob.await()

        assertTrue(controller.enabled)
        assertEquals("Fresh rule", controller.rules)
    }

    @Test fun moveFolderStateValidatesNormalizesSuggestsAndGuardsActions() {
        val item = record("i1", folder = "old/path", folderBy = InboxFolderBy.MODEL)
        val state = InboxMoveFolderState(
            record = item,
            knownSuggestions = listOf("old/path", "work/alerts"),
            hubFolders = listOf(InboxFolder("projects/alpha/ci", 3, 1)),
            locale = Locale.US,
        )

        state.pathInput = " /// ../ "
        assertTrue(state.hasRawInput)
        assertTrue(state.isInvalidInput)
        assertFalse(state.canMoveToPath)

        state.pathInput = " work//alerts "
        assertEquals("work/alerts", state.normalizedPath)
        assertFalse(state.isInvalidInput)
        assertTrue(state.canMoveToPath)
        assertFalse("work/alerts" in state.filteredSuggestions())

        state.pathInput = ""
        assertEquals(
            listOf("old", "old/path", "projects", "projects/alpha", "projects/alpha/ci", "work", "work/alerts"),
            state.filteredSuggestions(),
        )

        val manualUnfiled = InboxMoveFolderState(record("u1", folder = "", folderBy = InboxFolderBy.USER), emptyList(), emptyList())
        assertFalse(manualUnfiled.canMarkUnfiled)
        assertTrue(manualUnfiled.canLetAiDecide)

        val untouched = InboxMoveFolderState(record("u2", folder = null, folderBy = null), emptyList(), emptyList())
        assertTrue(untouched.canMarkUnfiled)
        assertFalse(untouched.canLetAiDecide)
    }

    @Test fun rowFolderBadgeHidesWhenHiddenOrFilteredToExactFolder() {
        assertEquals("engine", rowFolderBadge("work/alerts/engine", activeFolder = "", foldersVisible = true))
        assertEquals("engine", rowFolderBadge("work/alerts/engine", activeFolder = "work/alerts", foldersVisible = true))
        assertNull(rowFolderBadge("work/alerts/engine", activeFolder = "work/alerts/engine", foldersVisible = true))
        assertNull(rowFolderBadge("work/alerts/engine", activeFolder = "", foldersVisible = false))
        assertNull(rowFolderBadge(null, activeFolder = "", foldersVisible = true))
        assertNull(rowFolderBadge("", activeFolder = "", foldersVisible = true))
    }

    @Test fun pinnedRepositoryForwardsFolderCallsWithManagerPins() = runTest(StandardTestDispatcher()) {
        val base = FakeFoldersRepo()
        val pins = ManagerPins.of(listOf(listOf("inbox")), "mgr-side")!!
        val pinned = base.pinned(pins)

        pinned.inboxFolders()
        assertEquals("mgr-side", base.lastPinnedManager)

        base.lastPinnedManager = null
        pinned.updateInboxFolders(InboxFolderSettingsPatch(enabled = true))
        assertEquals("mgr-side", base.lastPinnedManager)

        base.lastPinnedManager = null
        pinned.moveInboxItemFolder(record("i1"), InboxFolderMove.Set("work/ci"))
        assertEquals("mgr-side", base.lastPinnedManager)
    }
}
