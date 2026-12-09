package persona.feature.agents.taskskernel

import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.ViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.LocalViewModelStoreOwner
import androidx.lifecycle.viewmodel.compose.viewModel
import dagger.hilt.android.EntryPointAccessors
import persona.core.contracts.api.CoreTasksApi
import persona.core.contracts.api.PersonalTodosApi
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TodoID
import persona.core.designsystem.currentAssistant
import persona.core.navigation.ChatRoute
import persona.core.navigation.CoreTaskDetailRoute
import persona.core.navigation.CoreTasksRoute
import persona.core.navigation.Navigator
import persona.core.navigation.PersonalTodoDetailRoute
import persona.core.navigation.PersonalTodosRoute
import persona.feature.agents.AgentsDependencies

/**
 * Retains per-manager [CoreTasksController] and [PersonalTodosController] instances across detail navigation
 * without touching legacy `TasksStore`.
 */
internal class TasksKernelControllersViewModel : ViewModel() {
    private val coreControllers = mutableMapOf<Pair<TaskManagerID, Int>, CoreTasksController>()
    private val personalControllers = mutableMapOf<Pair<TaskManagerID, Int>, PersonalTodosController>()

    fun core(manager: TaskManagerID, api: CoreTasksApi): CoreTasksController {
        val key = manager to System.identityHashCode(api)
        return coreControllers.getOrPut(key) { CoreTasksController(manager, api) }
    }

    fun personal(manager: TaskManagerID, api: PersonalTodosApi): PersonalTodosController {
        val key = manager to System.identityHashCode(api)
        return personalControllers.getOrPut(key) { PersonalTodosController(manager, api) }
    }
}

@Composable
private fun rememberAgentsDependencies(dependenciesOverride: AgentsDependencies?): AgentsDependencies {
    val context = LocalContext.current.applicationContext
    return remember(context, dependenciesOverride) {
        dependenciesOverride ?: EntryPointAccessors.fromApplication(context, AgentsDependencies::class.java)
    }
}

@Composable
private fun rememberCoreController(manager: TaskManagerID, api: CoreTasksApi): CoreTasksController {
    val owner = LocalViewModelStoreOwner.current
    return if (owner != null) {
        val holder = viewModel<TasksKernelControllersViewModel>(viewModelStoreOwner = owner)
        remember(holder, manager, api) { holder.core(manager, api) }
    } else {
        remember(manager, api) { CoreTasksController(manager, api) }
    }
}

@Composable
private fun rememberPersonalController(manager: TaskManagerID, api: PersonalTodosApi): PersonalTodosController {
    val owner = LocalViewModelStoreOwner.current
    return if (owner != null) {
        val holder = viewModel<TasksKernelControllersViewModel>(viewModelStoreOwner = owner)
        remember(holder, manager, api) { holder.personal(manager, api) }
    } else {
        remember(manager, api) { PersonalTodosController(manager, api) }
    }
}

@Composable
private fun TasksUnavailableHost(
    mode: TasksKernelMode,
    onBack: () -> Unit,
) {
    when (mode) {
        TasksKernelMode.CapabilityUnknown -> TasksCapabilityUnknownScreen(onBack = onBack)
        TasksKernelMode.AssistantOffline -> TasksAssistantOfflineScreen(onBack = onBack)
        TasksKernelMode.UpgradeRequired,
        TasksKernelMode.CoreTasksOnly,
        TasksKernelMode.DualViews,
        -> TasksUpgradeNoticeScreen(onBack = onBack)
    }
}

/** Host for `CoreTasksRoute`, `TodosRoute`, and `NewTodoRoute` (never falls back to legacy `TodosScreen`). */
@Composable
fun TasksKernelCoreListHost(
    navigator: Navigator,
    dependenciesOverride: AgentsDependencies? = null,
    openCreateInitially: Boolean = false,
) {
    val dependencies = rememberAgentsDependencies(dependenciesOverride)
    val hubFeatures by dependencies.hubFeatures().collectAsStateWithLifecycle()
    val assistant = currentAssistant()
    val coreApi = dependencies.coreTasksApi()
    val personalApi = dependencies.personalTodosApi()
    val routeState = remember(assistant, hubFeatures, coreApi, personalApi) {
        resolveTasksKernelRouting(
            current = assistant,
            hubFeatures = hubFeatures,
            hasCoreApi = coreApi != null,
            hasPersonalApi = personalApi != null,
        )
    }
    if (!routeState.coreTasksActive || coreApi == null) {
        TasksUnavailableHost(mode = routeState.mode, onBack = { navigator.back() })
        return
    }
    val controller = rememberCoreController(routeState.managerId, coreApi)
    CoreTasksScreen(
        controller = controller,
        access = routeState.coreAccess,
        canSearchRemote = routeState.canSearchCore,
        onOpenTask = { address ->
            navigator.navigate(CoreTaskDetailRoute(address.manager.raw, address.id.raw))
        },
        onBack = { navigator.back() },
        onOpenPersonalTodos = if (routeState.personalTodosAvailable) {
            { navigator.navigate(PersonalTodosRoute) }
        } else {
            null
        },
        initialCreateOpen = openCreateInitially,
    )
}

/** Host for `CoreTaskDetailRoute` and bare `TodoDetailRoute` (cold read by `(manager, id)`). */
@Composable
fun TasksKernelCoreDetailHost(
    manager: String?,
    taskId: String,
    navigator: Navigator,
    dependenciesOverride: AgentsDependencies? = null,
) {
    val dependencies = rememberAgentsDependencies(dependenciesOverride)
    val hubFeatures by dependencies.hubFeatures().collectAsStateWithLifecycle()
    val assistant = currentAssistant()
    val coreApi = dependencies.coreTasksApi()
    val personalApi = dependencies.personalTodosApi()
    val routeState = remember(assistant, hubFeatures, coreApi, personalApi, manager) {
        resolveTasksKernelRouting(
            current = assistant,
            hubFeatures = hubFeatures,
            hasCoreApi = coreApi != null,
            hasPersonalApi = personalApi != null,
            targetManagerId = manager,
        )
    }
    if (!routeState.coreTasksActive || coreApi == null) {
        TasksUnavailableHost(mode = routeState.mode, onBack = { navigator.back() })
        return
    }
    val address = remember(routeState.managerId, taskId) { TaskAddress(routeState.managerId, TaskID(taskId)) }
    val controller = rememberCoreController(routeState.managerId, coreApi)
    CoreTaskDetailScreen(
        address = address,
        controller = controller,
        canWrite = routeState.canWriteCore,
        onBack = { navigator.back() },
        onOpenTask = { next -> navigator.navigate(CoreTaskDetailRoute(next.manager.raw, next.id.raw)) },
        onOpenSession = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId)) },
    )
}

/**
 * Host for `PersonalTodosRoute`.
 * When `module.personal-todos` is off on the target manager, hides Personal To-dos completely
 * and routes single-home to [CoreTasksScreen] (never showing a Personal To-dos placeholder).
 */
@Composable
fun TasksKernelPersonalListHost(
    navigator: Navigator,
    dependenciesOverride: AgentsDependencies? = null,
) {
    val dependencies = rememberAgentsDependencies(dependenciesOverride)
    val hubFeatures by dependencies.hubFeatures().collectAsStateWithLifecycle()
    val assistant = currentAssistant()
    val coreApi = dependencies.coreTasksApi()
    val personalApi = dependencies.personalTodosApi()
    val routeState = remember(assistant, hubFeatures, coreApi, personalApi) {
        resolveTasksKernelRouting(
            current = assistant,
            hubFeatures = hubFeatures,
            hasCoreApi = coreApi != null,
            hasPersonalApi = personalApi != null,
        )
    }
    if (!routeState.coreTasksActive || coreApi == null) {
        TasksUnavailableHost(mode = routeState.mode, onBack = { navigator.back() })
        return
    }
    if (!routeState.personalTodosAvailable || personalApi == null) {
        val coreController = rememberCoreController(routeState.managerId, coreApi)
        CoreTasksScreen(
            controller = coreController,
            access = routeState.coreAccess,
            canSearchRemote = routeState.canSearchCore,
            onOpenTask = { address -> navigator.navigate(CoreTaskDetailRoute(address.manager.raw, address.id.raw)) },
            onBack = { navigator.back() },
            onOpenPersonalTodos = null,
        )
        return
    }
    val personalController = rememberPersonalController(routeState.managerId, personalApi)
    PersonalTodosScreen(
        controller = personalController,
        canDelegateToCore = routeState.canWriteCore,
        onOpenTodo = { id -> navigator.navigate(PersonalTodoDetailRoute(routeState.managerId.raw, id.raw)) },
        onOpenCoreTasks = { navigator.navigate(CoreTasksRoute) },
        onOpenCoreTask = { address -> navigator.navigate(CoreTaskDetailRoute(address.manager.raw, address.id.raw)) },
        onOpenSession = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId)) },
        onBack = { navigator.back() },
    )
}

/**
 * Host for `PersonalTodoDetailRoute`.
 * Collapses single-home to Core Task detail when `module.personal-todos` is off.
 */
@Composable
fun TasksKernelPersonalDetailHost(
    manager: String?,
    todoId: String,
    navigator: Navigator,
    dependenciesOverride: AgentsDependencies? = null,
) {
    val dependencies = rememberAgentsDependencies(dependenciesOverride)
    val hubFeatures by dependencies.hubFeatures().collectAsStateWithLifecycle()
    val assistant = currentAssistant()
    val coreApi = dependencies.coreTasksApi()
    val personalApi = dependencies.personalTodosApi()
    val routeState = remember(assistant, hubFeatures, coreApi, personalApi, manager) {
        resolveTasksKernelRouting(
            current = assistant,
            hubFeatures = hubFeatures,
            hasCoreApi = coreApi != null,
            hasPersonalApi = personalApi != null,
            targetManagerId = manager,
        )
    }
    if (!routeState.coreTasksActive || coreApi == null) {
        TasksUnavailableHost(mode = routeState.mode, onBack = { navigator.back() })
        return
    }
    if (!routeState.personalTodosAvailable || personalApi == null) {
        val address = remember(routeState.managerId, todoId) { TaskAddress(routeState.managerId, TaskID(todoId)) }
        val coreController = rememberCoreController(routeState.managerId, coreApi)
        CoreTaskDetailScreen(
            address = address,
            controller = coreController,
            canWrite = routeState.canWriteCore,
            onBack = { navigator.back() },
            onOpenTask = { next -> navigator.navigate(CoreTaskDetailRoute(next.manager.raw, next.id.raw)) },
            onOpenSession = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId)) },
        )
        return
    }
    val personalController = rememberPersonalController(routeState.managerId, personalApi)
    PersonalTodoDetailScreen(
        todoId = TodoID(todoId),
        controller = personalController,
        canDelegateToCore = routeState.canWriteCore,
        onBack = { navigator.back() },
        onOpenCoreTask = { address -> navigator.navigate(CoreTaskDetailRoute(address.manager.raw, address.id.raw)) },
        onOpenSession = { key -> navigator.navigate(ChatRoute(key.machineId, key.sessionId)) },
    )
}
