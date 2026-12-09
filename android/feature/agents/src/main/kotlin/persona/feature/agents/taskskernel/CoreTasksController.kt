package persona.feature.agents.taskskernel

import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import persona.core.contracts.api.CoreTaskAccept
import persona.core.contracts.api.CoreTaskAcceptance
import persona.core.contracts.api.CoreTaskBlocker
import persona.core.contracts.api.CoreTaskCreate
import persona.core.contracts.api.CoreTaskDoneCheck
import persona.core.contracts.api.CoreTaskFilter
import persona.core.contracts.api.CoreTaskPatch
import persona.core.contracts.api.CoreTaskQuery
import persona.core.contracts.api.CoreTaskRetry
import persona.core.contracts.api.CoreTasksApi
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TodoBlockerID
import persona.core.domain.tasks.CoreTasksStore

/**
 * UI action controller wrapping [CoreTasksStore] and [CoreTasksApi] for a single assistant.
 * Strictly forbids mutations when [canWrite] is false.
 */
class CoreTasksController(
    val manager: TaskManagerID,
    val api: CoreTasksApi,
    val store: CoreTasksStore = CoreTasksStore(manager, api),
    var canWrite: Boolean = false,
    var canSearch: Boolean = false,
) {
    private val mutableFilter = MutableStateFlow(CoreTaskFilter.Active)
    val filter = mutableFilter.asStateFlow()

    private val mutableSearch = MutableStateFlow("")
    val search = mutableSearch.asStateFlow()

    private val mutableBusy = MutableStateFlow(false)
    val busy = mutableBusy.asStateFlow()

    private val mutableLastDoneCheck = MutableStateFlow<Pair<TaskID, CoreTaskDoneCheck>?>(null)
    val lastDoneCheck = mutableLastDoneCheck.asStateFlow()

    fun currentQuery(): CoreTaskQuery = CoreTaskQuery(
        filter = mutableFilter.value,
        search = mutableSearch.value.trim().takeIf { canSearch && it.isNotEmpty() },
    )

    suspend fun refresh() {
        store.refresh(currentQuery())
    }

    suspend fun selectFilter(next: CoreTaskFilter) {
        mutableFilter.value = next
        store.refresh(currentQuery())
    }

    suspend fun updateSearch(text: String) {
        mutableSearch.value = text
        if (canSearch) {
            store.refresh(currentQuery())
        }
    }

    suspend fun loadNextPage() {
        store.loadNextPage()
    }

    suspend fun openDetail(taskId: TaskID) {
        store.openDetail(taskId)
        store.loadTimeline(taskId)
    }

    suspend fun loadBlockerCandidates(search: String? = null): Pair<List<TaskSummary>, Boolean> {
        val response = api.list(
            manager = manager,
            query = CoreTaskQuery(
                filter = CoreTaskFilter.Active,
                search = search?.trim()?.takeIf { canSearch && it.isNotEmpty() },
                limit = TasksKernelFormat.BLOCKER_PICKER_LIMIT,
            ),
        )
        return when (response) {
            is persona.core.contracts.api.ConditionalTaskRead.Updated ->
                response.value.tasks to (response.value.nextCursor != null)
            is persona.core.contracts.api.ConditionalTaskRead.NotModified ->
                emptyList<TaskSummary>() to false
        }
    }

    suspend fun createTask(title: String, notes: String?, operationId: String = UUID.randomUUID().toString()): Result<TaskAddress> =
        guardedWrite {
            val written = api.create(
                manager = manager,
                input = CoreTaskCreate(title = title.trim(), notes = notes?.trim()?.takeIf(String::isNotEmpty)),
                operationId = operationId,
            )
            store.refresh(currentQuery())
            written.task.address
        }

    suspend fun patchTask(address: TaskAddress, patch: CoreTaskPatch): Result<Unit> =
        guardedWrite {
            api.patch(address, patch)
            refreshDetailAndList(address)
        }

    suspend fun setSeen(address: TaskAddress, seen: Boolean): Result<Unit> =
        guardedWrite {
            api.setSeen(address, seen)
            refreshDetailAndList(address)
        }

    suspend fun setQuiet(address: TaskAddress, quiet: Boolean): Result<Unit> =
        guardedWrite {
            api.setQuiet(address, quiet)
            refreshDetailAndList(address)
        }

    suspend fun accept(address: TaskAddress, input: CoreTaskAccept): Result<CoreTaskAcceptance> =
        guardedWrite {
            val acceptance = api.accept(address, input)
            refreshDetailAndList(address)
            acceptance
        }

    suspend fun doneCheck(address: TaskAddress, apply: Boolean = false): Result<CoreTaskDoneCheck> =
        guardedWrite {
            val result = api.doneCheck(address, apply = apply)
            mutableLastDoneCheck.value = address.id to result
            if (apply) refreshDetailAndList(address)
            result
        }

    suspend fun retry(address: TaskAddress, input: CoreTaskRetry = CoreTaskRetry()): Result<Unit> =
        guardedWrite {
            api.retry(address, input)
            refreshDetailAndList(address)
        }

    suspend fun addBlocker(address: TaskAddress, blocker: CoreTaskBlocker): Result<Unit> =
        guardedWrite {
            api.addBlocker(address, blocker)
            refreshDetailAndList(address)
        }

    suspend fun satisfyBlocker(address: TaskAddress, blockerId: TodoBlockerID): Result<Unit> =
        guardedWrite {
            api.satisfyBlocker(address, blockerId)
            refreshDetailAndList(address)
        }

    suspend fun removeBlocker(address: TaskAddress, blockerId: TodoBlockerID): Result<Unit> =
        guardedWrite {
            api.removeBlocker(address, blockerId)
            refreshDetailAndList(address)
        }

    suspend fun deleteTask(address: TaskAddress): Result<Unit> =
        guardedWrite {
            api.delete(address)
            store.closeDetail()
            store.refresh(currentQuery())
        }

    private suspend fun refreshDetailAndList(address: TaskAddress) {
        store.openDetail(address.id)
        store.loadTimeline(address.id)
        store.refresh(currentQuery())
    }

    private suspend fun <T> guardedWrite(block: suspend () -> T): Result<T> {
        if (!canWrite) return Result.failure(IllegalStateException("Read-only or unknown task write capability"))
        mutableBusy.value = true
        return try {
            Result.success(block())
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            Result.failure(error)
        } finally {
            mutableBusy.value = false
        }
    }
}
