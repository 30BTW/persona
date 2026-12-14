package persona.feature.assistant

import android.content.res.Resources
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.CONVERSATION_GROUPS_MAX
import persona.core.contracts.api.ConversationGroup
import persona.core.contracts.api.ConversationGroupConflictException
import persona.core.contracts.api.ConversationGroupNotFoundException
import persona.core.contracts.api.ConversationGroupUnconfirmedException
import persona.core.contracts.api.ConversationGroupsSetting
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.Haptic
import persona.core.designsystem.JToastState
import persona.core.designsystem.operationFeedback
import persona.core.domain.effectiveConversationGroups
import persona.core.domain.moveConversationGroupTo
import persona.core.domain.movedConversationGroupTags
import persona.core.domain.nextConversationGroupColor
import persona.core.domain.renamedConversationGroupTags

/**
 * Coordinates sidebar conversation group mutations (#25988, aligned with web `conversation-groups-save.ts`):
 * - Applies immediate local previews so the UI responds without waiting for the round trip.
 * - Sends atomic conditional writes carrying `expected_conversation_groups`.
 * - Rolls back previews on failure, refreshes authoritative hub state, and shows localized errors (409/404/in-doubt).
 * - Offers Undo on Ungroup (chats retain their original tag; Undo restores the exact pre-ungroup list).
 */
@Stable
internal class SidebarConversationGroupController(
    private val management: AssistantManagement?,
    private val repository: AssistantRepository,
    private val scope: CoroutineScope,
    private val resources: Resources,
    private val haptics: (Haptic) -> Unit,
    private val feedback: AppFeedback?,
    private val toast: JToastState,
    private val onRenameFold: (from: String, to: String) -> Unit = { _, _ -> },
    private val onFailure: ((String) -> Unit)? = null,
) {
    private val lock = Mutex()

    /** Optimistic ordered groups while a group write is in flight; null when idle. */
    var previewGroups: List<ConversationGroup>? by mutableStateOf(null)
        private set

    /** Optimistic per-chat tags while a move/rename write is in flight. */
    var previewTags: Map<SessionKey, List<String>> by mutableStateOf(emptyMap())
        private set

    var busy: Boolean by mutableStateOf(false)
        private set

    /** Applies any in-flight optimistic group list and chat tag overrides onto [snapshot]. */
    fun applyPreview(snapshot: AssistantSnapshot): AssistantSnapshot {
        val nextGroups = previewGroups
        val nextTags = previewTags
        if (nextGroups == null && nextTags.isEmpty()) return snapshot
        return snapshot.copy(
            conversationGroups = nextGroups?.let { ConversationGroupsSetting(it, supported = true) }
                ?: snapshot.conversationGroups,
            conversations = if (nextTags.isEmpty()) {
                snapshot.conversations
            } else {
                snapshot.conversations.map { session ->
                    nextTags[session.key]?.let { session.copy(tags = it) } ?: session
                }
            },
        )
    }

    private fun currentExpected(snapshot: AssistantSnapshot = repository.assistant.value): List<ConversationGroup> =
        effectiveConversationGroups(
            setting = snapshot.conversationGroups,
            tagFilters = snapshot.conversationTagFilters,
            conditional = snapshot.conversationGroupsConditional,
        )

    private fun showNotice(message: String, action: FeedbackAction? = null, style: FeedbackStyle = FeedbackStyle.Info) {
        val sent = if (action != null) {
            feedback?.notice(message, action) == true
        } else {
            feedback?.notice(message, style) == true
        }
        if (!sent) {
            toast.show(FeedbackNotice(message, action = action, style = style))
        }
    }

    private fun reportError(error: Exception, isMove: Boolean) {
        val text = when (error) {
            is ConversationGroupUnconfirmedException ->
                resources.getString(R.string.assistant_group_unconfirmed)
            is ConversationGroupConflictException -> {
                val detail = error.message?.takeIf(String::isNotBlank)
                    ?: resources.getString(R.string.assistant_group_name_taken)
                resources.getString(
                    if (isMove) R.string.assistant_group_move_failed else R.string.assistant_group_save_failed,
                    detail,
                )
            }
            is ConversationGroupNotFoundException -> {
                val detail = error.message?.takeIf(String::isNotBlank)
                    ?: resources.getString(R.string.assistant_group_not_found)
                resources.getString(
                    if (isMove) R.string.assistant_group_move_failed else R.string.assistant_group_save_failed,
                    detail,
                )
            }
            else -> {
                val detail = operationFeedback(error).text.resolve(resources)
                resources.getString(
                    if (isMove) R.string.assistant_group_move_failed else R.string.assistant_group_save_failed,
                    detail,
                )
            }
        }
        onFailure?.invoke(text)
        showNotice(text, style = FeedbackStyle.Error)
    }

    /** Moves [session] into [destination] (or removes it from its group when [destination] is blank). */
    fun moveChatToGroup(session: Session, destination: String, color: String? = null) {
        val api = management ?: return
        val snapshot = repository.assistant.value
        if (!snapshot.conversationGroupsConditional) return
        val expected = currentExpected(snapshot)
        val target = destination.trim()
        val isNew = target.isNotEmpty() && expected.none { it.tag == target }
        if (isNew && expected.size >= CONVERSATION_GROUPS_MAX) return
        val nextTags = movedConversationGroupTags(session.tags, expected, target) ?: return
        val chosenColor = color?.takeIf(String::isNotBlank) ?: nextConversationGroupColor(expected)
        val optimisticGroups = if (isNew) expected + ConversationGroup(target, chosenColor) else expected
        haptics(Haptic.Tap)
        scope.launch {
            lock.withLock {
                busy = true
                if (isNew) previewGroups = optimisticGroups
                previewTags = previewTags + (session.key to nextTags)
                try {
                    api.setConversationGroup(
                        session = session.key,
                        group = target,
                        color = if (isNew) chosenColor else null,
                        expected = expected,
                    )
                    assistantAttempt { repository.refresh() }
                } catch (cancelled: CancellationException) {
                    withContext(NonCancellable) {
                        previewGroups = null
                        previewTags = previewTags - session.key
                    }
                    throw cancelled
                } catch (error: Exception) {
                    previewGroups = null
                    previewTags = previewTags - session.key
                    assistantAttempt { repository.refresh() }
                    reportError(error, isMove = true)
                } finally {
                    previewGroups = null
                    previewTags = previewTags - session.key
                    busy = false
                }
            }
        }
    }

    /** Reorders [tag] to [targetIndex] in the ordered group list. */
    fun moveGroup(tag: String, targetIndex: Int) {
        val snapshot = repository.assistant.value
        if (!snapshot.conversationGroupsConditional) return
        val expected = currentExpected(snapshot)
        val next = moveConversationGroupTo(expected, tag, targetIndex)
        if (next == expected) return
        saveGroups(next, expected)
    }

    /** Updates [tag]'s color immediately. */
    fun recolorGroup(tag: String, color: String) {
        val snapshot = repository.assistant.value
        if (!snapshot.conversationGroupsConditional) return
        val expected = currentExpected(snapshot)
        val next = expected.map { if (it.tag == tag) it.copy(color = color) else it }
        if (next == expected) return
        saveGroups(next, expected)
    }

    /** Removes [tag] from the group list (chats keep their tag) and offers Undo to restore the exact previous list. */
    fun ungroup(tag: String) {
        val snapshot = repository.assistant.value
        if (!snapshot.conversationGroupsConditional) return
        val expected = currentExpected(snapshot)
        val next = expected.filterNot { it.tag == tag }
        if (next.size == expected.size) return
        saveGroups(next, expected) {
            val undo = FeedbackAction(resources.getString(R.string.assistant_group_undo)) {
                saveGroups(next = expected, expected = next)
            }
            showNotice(
                message = resources.getString(R.string.assistant_group_ungrouped, tag),
                action = undo,
                style = FeedbackStyle.Info,
            )
        }
    }

    /** Saves [next] conditionally against [expected] via `PUT /api/v1/assistant/conversation-groups`. */
    fun saveGroups(
        next: List<ConversationGroup>,
        expected: List<ConversationGroup>,
        onConfirmed: (() -> Unit)? = null,
    ) {
        val api = management ?: return
        haptics(Haptic.Tap)
        scope.launch {
            lock.withLock {
                busy = true
                val previousSetting = repository.assistant.value.conversationGroups
                previewGroups = next
                var updateRepo: suspend (ConversationGroupsSetting) -> Unit = {}
                try {
                    updateRepo = repository.conversationGroupsUpdater()
                    updateRepo(ConversationGroupsSetting(next, supported = true))
                    api.saveConversationGroups(groups = next, expected = expected)
                    assistantAttempt { repository.refresh() }
                    onConfirmed?.invoke()
                } catch (cancelled: CancellationException) {
                    withContext(NonCancellable) {
                        previewGroups = null
                        updateRepo(previousSetting)
                    }
                    throw cancelled
                } catch (error: Exception) {
                    previewGroups = null
                    updateRepo(previousSetting)
                    assistantAttempt { repository.refresh() }
                    reportError(error, isMove = false)
                } finally {
                    previewGroups = null
                    busy = false
                }
            }
        }
    }

    /** Renames [from] to [to] across the group list, tag filters, and every chat. */
    fun renameGroup(from: String, to: String) {
        val api = management ?: return
        val snapshot = repository.assistant.value
        if (!snapshot.conversationGroupsConditional) return
        val trimmedTo = to.trim()
        if (trimmedTo.isEmpty() || trimmedTo == from) return
        val expected = currentExpected(snapshot)
        val optimisticGroups = expected.map { if (it.tag == from) it.copy(tag = trimmedTo) else it }
        val optimisticTags = buildMap {
            for (chat in snapshot.conversations) {
                renamedConversationGroupTags(chat.tags, from, trimmedTo)?.let { put(chat.key, it) }
            }
        }
        haptics(Haptic.Tap)
        scope.launch {
            lock.withLock {
                busy = true
                val previousSetting = repository.assistant.value.conversationGroups
                previewGroups = optimisticGroups
                previewTags = previewTags + optimisticTags
                var updateRepo: suspend (ConversationGroupsSetting) -> Unit = {}
                try {
                    updateRepo = repository.conversationGroupsUpdater()
                    updateRepo(ConversationGroupsSetting(optimisticGroups, supported = true))
                    api.renameConversationGroup(from = from, to = trimmedTo, expected = expected)
                    onRenameFold(from, trimmedTo)
                    assistantAttempt { repository.refresh() }
                } catch (cancelled: CancellationException) {
                    withContext(NonCancellable) {
                        previewGroups = null
                        previewTags = previewTags - optimisticTags.keys
                        updateRepo(previousSetting)
                    }
                    throw cancelled
                } catch (error: Exception) {
                    previewGroups = null
                    previewTags = previewTags - optimisticTags.keys
                    updateRepo(previousSetting)
                    assistantAttempt { repository.refresh() }
                    reportError(error, isMove = false)
                } finally {
                    previewGroups = null
                    previewTags = previewTags - optimisticTags.keys
                    busy = false
                }
            }
        }
    }
}

@Composable
internal fun rememberSidebarConversationGroupController(
    management: AssistantManagement?,
    repository: AssistantRepository,
    scope: CoroutineScope,
    resources: Resources,
    haptics: (Haptic) -> Unit,
    feedback: AppFeedback?,
    toast: JToastState,
    onRenameFold: (from: String, to: String) -> Unit = { _, _ -> },
    onFailure: ((String) -> Unit)? = null,
): SidebarConversationGroupController = remember(management, repository, scope, resources, haptics, feedback, toast) {
    SidebarConversationGroupController(
        management = management,
        repository = repository,
        scope = scope,
        resources = resources,
        haptics = haptics,
        feedback = feedback,
        toast = toast,
        onRenameFold = onRenameFold,
        onFailure = onFailure,
    )
}
