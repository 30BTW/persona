package persona.feature.assistant

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.CoreText
import persona.core.contracts.Direction
import persona.core.contracts.DirectionTaskState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.designsystem.JSpinner
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaFace
import persona.core.designsystem.PersonaState
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SpinnerTokens
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.resolve
import persona.core.designsystem.text

@Composable
internal fun sidebarConversationTreeEnabled(): Boolean =
    LocalAppStyleStore.current?.sidebarConversationTreeEnabled?.collectAsStateWithLifecycle()?.value ?: true

internal fun Direction.needsYouWithLooseRequests(): Int {
    val taskAgents = tasks.flatMap { it.agents }.flatMap { it.flatten() }.mapTo(HashSet()) { it.key }
    val looseNeedsYou = sessions
        .distinctBy { it.key }
        .count {
            it.key !in taskAgents &&
                persona.core.contracts.AgentState.of(it.state.ifEmpty { null }, null) == persona.core.contracts.AgentState.NeedsYou
        }
    return counts.needsYou + looseNeedsYou
}

/**
 * A sidebar row's attention words split by emphasis (U8): [urgent] (needs you / to verify) keeps the urgent
 * attention colour, while [deferred] (Can wait) is listed neutrally in ink3 and never joins the urgent count.
 * [combined] is the neutral text for wide rows and accessibility.
 */
internal data class SidebarCountsLabel(
    val urgent: String? = null,
    val deferred: String? = null,
) {
    val combined: String? get() = listOfNotNull(urgent, deferred).takeIf { it.isNotEmpty() }?.joinToString(" · ")
}

/**
 * Attention label for an ordinary conversation home, strictly matching Web `conversationDirectionCounts` /
 * `directionHint` and Apple `SidebarConversationTaskPresentation.countsWithLooseRequests`: counts `counts.needsYou`
 * plus any loose filed session in `needs_you` (deduplicating only agents already listed under tasks, never excluding
 * pinned sessions so every client reports the same count for the same server projection), plus optional owner
 * verification (`user_check`) when present. Deferred owner decisions (`can_wait`) are listed neutrally and never
 * join the Needs You count (U8). Returns null when nothing needs attention.
 */
internal fun conversationCountsParts(
    direction: Direction?,
    resources: android.content.res.Resources,
): SidebarCountsLabel {
    if (direction == null) return SidebarCountsLabel()
    val needsYou = direction.needsYouWithLooseRequests()
    val userCheck = direction.counts.userCheck.coerceIn(0, direction.counts.review)
    val urgent = listOfNotNull(
        needsYou.takeIf { it > 0 }?.let { resources.getString(R.string.assistant_leader_needs_you, it) },
        userCheck.takeIf { it > 0 }?.let { resources.getString(R.string.assistant_sidebar_tree_verify_count, it) },
    ).takeIf { it.isNotEmpty() }?.joinToString(" · ")
    val deferred = direction.counts.canWait.takeIf { it > 0 }
        ?.let { CoreText.of(CoreText.Key.DirectionCountDeferred, it).resolve(resources) }
    return SidebarCountsLabel(urgent = urgent, deferred = deferred)
}

internal fun conversationCountsLabel(
    direction: Direction?,
    resources: android.content.res.Resources,
): String? = conversationCountsParts(direction, resources).combined

internal data class MainSidebarActivity(
    val running: Boolean,
    val needsYou: Int,
    val stuck: Int,
    val review: Int,
    val userCheck: Int,
    /** Deferred owner decisions (Can wait): listed neutrally, never part of the urgent [pending] total (U8). */
    val canWait: Int = 0,
) {
    val pending: Int get() = needsYou + stuck + review + userCheck

    /** Accessible label of the urgent [pending] badge only; deferred has its own sibling text and is not repeated here. */
    @Composable
    fun pendingLabel(): String = listOfNotNull(
        needsYou.takeIf { it > 0 }?.let { stringResource(R.string.assistant_leader_needs_you, it) },
        stuck.takeIf { it > 0 }?.let { stringResource(R.string.assistant_sidebar_tree_stuck_count, it) },
        review.takeIf { it > 0 }?.let { stringResource(R.string.assistant_sidebar_tree_review_count, it) },
        userCheck.takeIf { it > 0 }?.let { stringResource(R.string.assistant_sidebar_tree_verify_count, it) },
    ).joinToString(" · ")

    /** Neutral deferred count for the main row; null when none. Never part of [pending]. */
    @Composable
    fun deferredLabel(): String? =
        canWait.takeIf { it > 0 }?.let { CoreText.of(CoreText.Key.DirectionCountDeferred, it).text() }
}

/** Count each confirmed task once. A scalar from an older feed has no identities to join against the tree. */
internal fun mainSidebarActivity(
    main: Session?,
    mainKey: SessionKey?,
    secretary: Direction?,
    conversationHomes: List<Direction>,
    requests: List<Interaction>,
): MainSidebarActivity {
    val counts = secretary?.counts
    val needsYou = counts?.needsYou ?: 0
    val related = requests.filter { request ->
        mainKey != null && (request.sessionKey == mainKey || request.homeKey == mainKey ||
            (request.machineId == mainKey.machineId && request.foldedSide == mainKey.sessionId))
    }
    val direct = if (related.isEmpty() || (needsYou > 0 && secretary?.tasks.isNullOrEmpty())) {
        maxOf(needsYou, main?.pendingInteractions ?: 0)
    } else {
        val placedAgents = buildSet {
            val countedTasks = secretary?.tasks.orEmpty().filter {
                it.state == DirectionTaskState.NeedsYou || it.state == DirectionTaskState.Stuck || it.state == DirectionTaskState.Review
            }
            val sidebarAgents = countedTasks.flatMap { it.agents } + conversationHomes.flatMap { home ->
                home.tasks.flatMap { it.agents } + home.sessions
            }
            sidebarAgents.flatMap { it.flatten() }.forEach { add(it.key) }
        }
        val represented = requests.asSequence().filter { it.sessionKey in placedAgents }
            .map(Interaction::sidebarRequestIdentity).toHashSet()
        needsYou + related.asSequence()
            .filter { it.countsForSidebar() && it.sidebarRequestIdentity() !in represented }
            .distinctBy(Interaction::sidebarRequestIdentity)
            .count()
    }
    val review = counts?.review ?: 0
    val verify = (counts?.userCheck ?: 0).coerceIn(0, review)
    return MainSidebarActivity(
        running = secretary?.running == true || main?.conversationStatus() == Status.Working,
        needsYou = direct,
        stuck = counts?.stuck ?: 0,
        review = review - verify,
        userCheck = verify,
        canWait = counts?.canWait ?: 0,
    )
}

private fun Interaction.sidebarRequestIdentity() =
    manager to (mirrorOf?.takeIf(String::isNotBlank) ?: id)

private fun Interaction.countsForSidebar(): Boolean =
    !delegating && !answerLocked && (kind == "question" || kind == "elicitation" || delegate != null ||
        (kind == "permission" && (ownerProposal == true || secret == true || !fields.isNullOrEmpty())))

@Composable
internal fun MainSidebarAvatar(running: Boolean) {
    val working = Status.Working.localizedLabel
    Box(
        Modifier.size(Tokens.Size.wellXS).clearAndSetSemantics {
            if (running) contentDescription = working
        },
        contentAlignment = Alignment.Center,
    ) {
        PersonaFace(PersonaState.Idle, size = Tokens.Size.iconXS)
        if (running) {
            JSpinner(
                Modifier.size(Tokens.Size.wellXS).testTag("sidebar-main-progress"),
                color = PersonaTheme.palette.status(Status.Working).dot,
                stroke = SpinnerTokens.compactStroke,
            )
        }
    }
}
