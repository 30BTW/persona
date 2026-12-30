package persona.core.domain.tasks

import persona.core.contracts.Todo
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary

// Cross-surface Needs-you rules shared by the conversation tray and the pipeline dock (web
// `role-pipeline-attention.ts`, `todo-triage.ts`; harmony `AssistantTrays.ets`). Kept in core:domain so the tray
// projection and the U8 conservation contract read the same predicates the dock draws.

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
fun Todo.rolePipelineEffectiveState(): RolePipelineEffectiveState? {
    val summary = rolePipeline ?: return null
    summary.effectiveState?.let { return it }
    return when (val state = summary.state) {
        RolePipelineState.Ready -> RolePipelineEffectiveState.Ready
        RolePipelineState.Running -> RolePipelineEffectiveState.Running
        RolePipelineState.Rework -> RolePipelineEffectiveState.Rework
        RolePipelineState.PendingReview -> RolePipelineEffectiveState.PendingReview
        RolePipelineState.Completed -> RolePipelineEffectiveState.Completed
        RolePipelineState.NeedsUser -> RolePipelineEffectiveState.NeedsUser
        RolePipelineState.Cancelled -> RolePipelineEffectiveState.Cancelled
        is RolePipelineState.Unknown -> RolePipelineEffectiveState.Unknown(state.raw)
    }
}

private fun isOpenPipelineState(state: RolePipelineEffectiveState?): Boolean =
    state != null && state != RolePipelineEffectiveState.Completed && state != RolePipelineEffectiveState.Cancelled &&
        state != RolePipelineEffectiveState.TaskWaiting && state != RolePipelineEffectiveState.Closed

/** Whether the dock shows this pipeline. The server's `visible_in_dock` is authoritative; closed, cancelled,
 *  superseded and completed tasks never show. An older manager falls back to its effective state and the task's own
 *  closure clocks, keeping only a real failed start that closed on launch. */
fun Todo.rolePipelineVisibleInDock(): Boolean {
    val summary = rolePipeline ?: return false
    if (isCancelled || cancelledAt != null || failedStartSuperseded == true ||
        phase == CoreTaskPhase.Done || phase == CoreTaskPhase.Cancelled || view?.phase == TodoPhase.Done
    ) return false
    val state = rolePipelineEffectiveState()
    if (doneAt != null && state != RolePipelineEffectiveState.Failed) return false
    val visible = summary.visibleInDock
    if (visible != null) return visible
    return isOpenPipelineState(state)
}

/** The single authoritative attention category. Newer managers project `attention_state` and
 *  `owner_action_required`; an older manager falls back to the same rules from its effective state. */
fun Todo.rolePipelineAttention(): RolePipelineAttentionState {
    val summary = rolePipeline ?: return RolePipelineAttentionState.Terminal
    summary.attentionState?.let { return it }
    val state = rolePipelineEffectiveState()
    if (!isOpenPipelineState(state)) return RolePipelineAttentionState.Terminal
    summary.ownerActionRequired?.let {
        return if (it) RolePipelineAttentionState.OwnerActionRequired else RolePipelineAttentionState.AutoProcessing
    }
    return when (state) {
        RolePipelineEffectiveState.NeedsUser,
        RolePipelineEffectiveState.Blocked,
        RolePipelineEffectiveState.Failed,
        RolePipelineEffectiveState.Interrupted -> RolePipelineAttentionState.OwnerActionRequired
        else -> RolePipelineAttentionState.AutoProcessing
    }
}

/** A parked or externally waiting pipeline is handled outside the dock's "needs you" count. */
fun Todo.rolePipelineParked(): Boolean {
    if (supervision?.state == "parked") return true
    if (view?.section == TodoListSection.CanWait) return true
    return wait != null && supervision?.state != "needs_user"
}

/** Whether this pipeline belongs in the owner's "needs you" count: visible in the dock, the server (or an older
 *  manager's state) says owner action is required, and it is not parked outside the owner's action. */
fun Todo.rolePipelineNeedsOwner(): Boolean {
    val summary = rolePipeline ?: return false
    if (!rolePipelineVisibleInDock()) return false
    if (rolePipelineAttention() != RolePipelineAttentionState.OwnerActionRequired) return false
    if (rolePipelineParked()) return false
    // Older managers did not fold a supervisor's own needs_user round into the task's phase; a dismissed or deferred
    // supervisor round is not the owner's action. Newer managers project the authoritative attention_state instead.
    if (summary.attentionState == null && summary.ownerActionRequired == null &&
        rolePipelineEffectiveState() == RolePipelineEffectiveState.NeedsUser &&
        supervision?.state == "needs_user"
    ) {
        if (decisionDismissed() || activeDecisionLater() != null) return false
    }
    return true
}

/** The task's scope home: effective direction, explicit direction, then the supervising conversation for a direct
 *  owner request, else origin, supervisor and the ephemeral ask conversation. A blank result is a home-less task,
 *  shown on Main. */
fun Todo.todoScopeHome(): String {
    effectiveDirectionId?.trim()?.takeIf { it.isNotEmpty() }?.let { return it }
    directionId?.trim()?.takeIf { it.isNotEmpty() }?.let { return it }
    val originValue = origin?.trim().orEmpty()
    val supervisorValue = supervision?.supervisor?.trim().orEmpty()
    if (originValue.isNotEmpty()) {
        if (supervisorValue.isNotEmpty() && supervisorValue != originValue && todoDirectDecision()) return supervisorValue
        return originValue
    }
    if (supervisorValue.isNotEmpty()) return supervisorValue
    if (id.startsWith("todo_ask_")) return ask?.askConversation?.trim().orEmpty()
    return ""
}

/** Whether this task is attributed to a scope other than [conversation]. */
fun Todo.belongsToOtherScope(conversation: String): Boolean {
    val home = todoScopeHome()
    return home.isNotEmpty() && home != conversation.trim()
}

/** The server's section decision for Needs you, or null when the projection is absent or unreadable. */
fun Todo.hubNeedsYouSection(): Boolean? {
    val projected = view
    if (projected != null) {
        if (!isKnownTodoView(projected)) return null
        return projected.section == TodoListSection.NeedsYou
    }
    return when (phase) {
        CoreTaskPhase.NeedsYou -> true
        null, is CoreTaskPhase.Unknown -> null
        else -> false
    }
}

/** The owner delivery hold that asks the owner to unblock a finished task. */
fun Todo.ownerDeliveryApproval(): Boolean = hold?.unblock == HoldUnblock.User

/**
 * True only for the narrow summary synthesized for a Core list row before a server view is known.
 * A real server view carrying a newer closed enum or any other server field is not narrow and keeps validation.
 */
private fun isSyntheticNarrowTodoView(view: TodoSummary): Boolean =
    view.phase !is TodoPhase.Unknown &&
        view.section !is TodoListSection.Unknown &&
        view.reason == TodoReason.Unknown("") &&
        view.line == null &&
        view.since == null &&
        view.nextChangeAt == null &&
        view.rank == 0 &&
        view.seen == null &&
        view.inactive == null &&
        view.asks == null &&
        view.steps == null &&
        view.closeGuard == null

/** A pure decision-recheck row whose question the hub asks the client to revalidate before counting. */
fun Todo.recheckDecision(): Boolean {
    if (freshness != "recheck") return false
    val projected = view
    if (projected == null || isSyntheticNarrowTodoView(projected)) {
        if (needs != null) return needs?.kind == CoreTaskNeedsKind.Decision
    } else {
        // An unreadable real view (including a closed enum from a newer server) rejects conservatively.
        if (!isKnownTodoView(projected)) return false
        if (projected.reason != TodoReason.OwnerDecides && projected.reason != TodoReason.CanWait) return false
        if (projected.asks.orEmpty().any { it.kind != "decision" || it.home != "todo" }) return false
    }
    return askPending == true || openAsk != null || supervision?.state == "needs_user"
}

/** A quiet task's owner request follows its supervisor conversation (web `quietOwnerRequestSupervisor`). */
fun Todo.quietOwnerRequestSupervisor(): String? {
    if (!quiet || isDone || isCancelled || isClosedForHistory()) return null
    val ask = openAsk
    val outcome = ask?.outcome.orEmpty()
    if (ownerDeliveryApproval() || reviewState == "needs_user" || outcome == "decide" || outcome == "cannot") {
        return supervision?.supervisor?.trim()?.takeIf(String::isNotEmpty)
    }
    return null
}

/** Main gathers requests across Assistant unless Main itself handed this task to another supervisor. */
fun Todo.ownerRequestElsewhere(conversation: String, isMain: Boolean = false): Boolean {
    val supervisor = quietOwnerRequestSupervisor() ?: return false
    return supervisor != conversation.trim() && (!isMain || origin?.trim() == conversation.trim())
}

/** Whether the task's own decision is directly the owner's (a review or a decision-shaped ask). */
fun Todo.todoDirectDecision(): Boolean {
    if (isDone) return false
    val ask = openAsk
    val review = reviewState
    val outcome = ask?.outcome.orEmpty()
    return review == "user_check" || review == "needs_user" ||
        (ask != null && (!ask.question.isNullOrBlank() || !ask.options.isNullOrEmpty() || outcome.isEmpty() ||
            outcome == "decide" || !ask.whyOwner.isNullOrBlank()))
}

/** A parked or externally waiting task has no owner action to carry. */
fun Todo.isParkedNeedsYouTask(): Boolean =
    supervision?.state == "parked" || view?.section == TodoListSection.Waiting

/** An open urgent decision the owner can act on now (ask, supervisor review, or an active role pipeline).
 *  Calm `user_check` verifications belong in [AssistantEntries.verify] rather than carrying child Needs-you waits. */
fun Todo.todoHasOpenDecision(): Boolean {
    if (isDone || isCancelled || isParkedNeedsYouTask()) return false
    if (decisionDismissed() || activeDecisionLater() != null || heldForBriefing() || recheckDecision()) return false
    val review = reviewState
    if (review == "user_check") return userCheckEscalates() || (!isSupersededFailedStart() && rolePipelineNeedsOwner())
    return openAsk != null || review == "needs_user" ||
        (!isSupersededFailedStart() && rolePipelineNeedsOwner())
}

/** Whether the cardless pipeline has its own conversation home (origin, direction, supervisor or conversation link).
 *  A pipeline with a home counts on that scope's surface; the dock is a non-additive view of the same slot. */
fun Todo.rolePipelineHasScopeHome(): Boolean =
    !origin.isNullOrBlank() || !effectiveDirectionId.isNullOrBlank() || !directionId.isNullOrBlank() ||
        !conversationId.isNullOrBlank() || !(supervision?.supervisor.isNullOrBlank() ?: true)

/** Whether the pipeline task itself already owns a tray request: an owner delivery approval or an active,
 *  un-suppressed needs-you projection. Hidden decisions are not counted on the tray and stay out of this rule. */
fun Todo.rolePipelineHasTrayTaskRequest(): Boolean {
    if (ownerDeliveryApproval()) return true
    if (quiet || heldForBriefing() || isClosedForHistory() || decisionDismissed() ||
        activeDecisionLater() != null || recheckDecision()
    ) return false
    val section = hubNeedsYouSection()
    if (section == true) return true
    if (section == false) return false
    return openAsk?.outcome == "decide"
}

private fun Todo.pipelineSuppressedForCount(hasLiveAsk: Boolean): Boolean {
    if (heldForBriefing() || view?.section == TodoListSection.CanWait) return true
    if (decisionDismissed() || activeDecisionLater() != null) return true
    if (recheckDecision() && !ownerDeliveryApproval()) return true
    if (isSupersededFailedStart() || failedStartSuperseded == true) return true
    if (isClosedForHistory() || isCancelled || isDone || view?.section == TodoListSection.Done) return true
    if (quiet && !ownerDeliveryApproval()) return true
    return hasLiveAsk && rolePipelineHasTrayTaskRequest()
}

/** Whether the pipeline dock owns the owner-attention count: only a cardless owner-action pipeline with no scope
 *  surface home (the dock slot), no live direct ask, no task-level tray request, and no suppression in force. */
fun Todo.rolePipelineDockOwnsCount(hasLiveAsk: Boolean = false): Boolean {
    if (!rolePipelineNeedsOwner()) return false
    if (hasLiveAsk || rolePipelineHasTrayTaskRequest()) return false
    if (rolePipelineHasScopeHome()) return false
    if (pipelineSuppressedForCount(hasLiveAsk)) return false
    return true
}

/** Whether a pipeline row is active on its owning scope surface once every suppression predicate holds. */
fun Todo.rolePipelineTrayActive(): Boolean {
    if (!rolePipelineNeedsOwner()) return false
    if (heldForBriefing() || view?.section == TodoListSection.CanWait) return false
    if (decisionDismissed() || activeDecisionLater() != null) return false
    if (recheckDecision() && !ownerDeliveryApproval()) return false
    if (isSupersededFailedStart() || failedStartSuperseded == true) return false
    if (isClosedForHistory() || isCancelled || isDone || view?.section == TodoListSection.Done) return false
    return true
}
