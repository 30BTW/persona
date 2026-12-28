package persona.android.di

import android.app.Application
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flatMapLatest
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.stateIn
import persona.android.PersonaApp
import persona.core.contracts.api.AssistantInboxTrays
import persona.feature.chat.ChatAppBindings
import persona.feature.chat.TodoRestores
import persona.platform.shortcuts.MainChatTray
import persona.platform.shortcuts.MainChatTraySource
import javax.inject.Singleton

/**
 * The main chat widget's Needs you inputs (#23995): the selected group's tasks store (the one the chat page's tray reads),
 * the Inbox's drafts for that pairing and this device's restored to-dos, so the widget counts what the tray counts.
 */
@Module
@InstallIn(SingletonComponent::class)
object MainChatTrayModule {
    @Provides @Singleton
    fun mainChatTray(application: Application, owner: ChatDataOwner, inbox: AssistantInboxTrays): MainChatTraySource =
        StoreMainChatTray(owner.wiring, inbox, TodoRestores(application), (application as PersonaApp).scope)
}

@OptIn(ExperimentalCoroutinesApi::class)
internal class StoreMainChatTray(
    private val wiring: StateFlow<ChatAppBindings?>,
    inbox: AssistantInboxTrays,
    restores: TodoRestores,
    scope: CoroutineScope,
) : MainChatTraySource {
    private val restored: Flow<Map<String, Long>> = callbackFlow {
        trySend(restores.read())
        val unregister = restores.observe { trySend(it) }
        awaitClose { unregister() }
    }

    /** The pairing and the main conversation of the last [load]. */
    private val main = MutableStateFlow<Pair<String, String>?>(null)

    override val tray: StateFlow<MainChatTray?> = wiring.flatMapLatest { bindings ->
        val tasks = bindings?.tasks ?: return@flatMapLatest flowOf(null)
        val features = tasks.features ?: MutableStateFlow(emptySet())
        // No page of the main conversation need be open, so its feed is held here for as long as it is counted.
        val held = main.flatMapLatest { last ->
            if (last?.first == bindings.scope.path) tasks.feedsFor(last.second) else tasks.feeds
        }
        val lists = combine(tasks.todos, tasks.plans, held, tasks.later, features) { todos, plans, feeds, later, hub ->
            MainChatTray(todos, plans.values, feeds, later, hierarchy = "sessions_hierarchy" in hub)
        }
        combine(lists, inbox.drafts(bindings.scope.path), restored) { base, drafts, restoredMap ->
            base.copy(inboxDrafts = drafts, restored = restoredMap)
        }
    }.distinctUntilChanged().stateIn(scope, SharingStarted.Eagerly, null)

    override fun load(conversation: String) {
        val bindings = wiring.value ?: return
        if (conversation.isBlank()) return
        main.value = bindings.scope.path to conversation
        bindings.tasks?.load(conversation)
    }
}
