package persona.feature.assistant.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import persona.core.contracts.GroupKeys
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.MemoryDreamBoundaryPattern
import persona.core.contracts.api.MemoryDreamProposal
import persona.core.contracts.api.MemoryDreamProposalConflictException
import persona.core.contracts.api.MemoryDreamProposalDecisionResponse
import persona.core.contracts.api.MemoryDreamProposalDeniedException
import persona.core.contracts.api.MemoryDreamProposalEntityKind
import persona.core.contracts.api.MemoryDreamProposalForbiddenException
import persona.core.contracts.api.MemoryDreamProposalLang
import persona.core.contracts.api.MemoryDreamProposalScope
import persona.core.contracts.api.MemoryDreamProposalStatus
import persona.core.contracts.api.MemoryDreamProposalsResponse
import persona.core.contracts.api.MemoryDreamRegressionGateStatus
import persona.core.contracts.generated.MemoryDreamKind
import persona.core.contracts.generated.MemoryDreamPhase
import persona.core.contracts.generated.MemoryDreamReason
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamSourceKind
import persona.core.contracts.generated.MemoryDreamState
import persona.core.contracts.generated.MemoryDreamStatus
import persona.core.contracts.generated.MemoryDreamUndo
import persona.core.contracts.parseTime
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.currentLocale
import persona.core.hub.HubFailure
import persona.core.navigation.HubLinks
import persona.core.navigation.HubPage
import persona.core.navigation.MessageJumps
import persona.feature.assistant.R
import persona.feature.assistant.conversationTime
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlin.time.Duration.Companion.seconds

/** Failure shown above pending proposals; each state has its own plain-language message. */
internal enum class MemoryDreamProposalError { GateConflict, Conflict, Denied, Forbidden, Failed }

internal data class MemoryDreamFeedbackState(
    val status: MemoryDreamStatus? = null,
    val readFailed: Boolean = false,
    val undoing: String? = null,
    val undoFailed: String? = null,
    val proposals: List<MemoryDreamProposal> = emptyList(),
    val regressionCount: Int = 0,
    /** Proposal ids with a decision request in flight; one request per id at a time. */
    val decidingIds: Set<String> = emptySet(),
    /** Subset of [decidingIds] whose in-flight request is an approval, for button progress. */
    val approvingIds: Set<String> = emptySet(),
    /** Failure per proposal id; a success or retry only clears that proposal's own error. */
    val proposalErrors: Map<String, MemoryDreamProposalError> = emptyMap(),
    /** Increments when the proposal list or support state changes; fences open confirmation dialogs. */
    val proposalsRevision: Long = 0L,
    /** False when the hub or pairing does not offer suggestions; the proposals section stays hidden. */
    val proposalsSupported: Boolean = true,
) {
    fun run(id: String?): MemoryDreamRun? = status?.history?.find { it.id.raw == id }
        ?: status?.last?.takeIf { it.id.raw == id }

    val showsProposals: Boolean
        get() = proposalsSupported && (proposals.isNotEmpty() || proposalErrors.isNotEmpty())
}

/**
 * Pure decision and visibility policy for memory organization proposals. Production code calls it for every
 * transition; tests inject single-rule subclasses to prove the state machine catches regressions.
 */
internal open class MemoryDreamProposalPolicy {
    var scopeGeneration: Long = 0L
        private set
    var loadSeq: Long = 0L
        private set
    var pageVisible: Boolean = true
        private set

    /** Invalidates in-flight reads for a new manager or owner scope. */
    open fun resetScope() {
        scopeGeneration++
        loadSeq++
    }

    /** Clears every proposal field when the manager or owner changes, so the next scope never shows old rows. */
    open fun scopeReset(state: MemoryDreamFeedbackState): MemoryDreamFeedbackState = MemoryDreamFeedbackState()

    open fun setVisible(visible: Boolean) {
        pageVisible = visible
    }

    /** Hidden pages and back-stack entries stop polling; only the visible memory page watches. */
    open fun allowsWatch(): Boolean = pageVisible

    open fun beginLoad(): Long = ++loadSeq

    open fun invalidateLoads() {
        loadSeq++
    }

    open fun isLoadCurrent(token: Long, generation: Long): Boolean =
        token == loadSeq && generation == scopeGeneration

    /** Per-proposal single flight: the same proposal id never has two decisions in flight. */
    open fun canStartDecision(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        approve: Boolean,
    ): Boolean {
        if (proposal.id.raw in state.decidingIds) return false
        if (proposal.status != MemoryDreamProposalStatus.Pending) return false
        if (approve && !approvalAllowed(proposal)) return false
        return true
    }

    /** Known scopes only; an unknown future scope must never be approved by this client. */
    open fun scopeAllowed(proposal: MemoryDreamProposal): Boolean =
        proposal.scope == MemoryDreamProposalScope.EntityStyle || proposal.scope == MemoryDreamProposalScope.GlobalBoundary

    /** Fail closed: a proposal is approvable only for a known scope and, with a replay summary, a ready gate. */
    open fun approvalAllowed(proposal: MemoryDreamProposal): Boolean =
        scopeAllowed(proposal) && (proposal.regression?.let { it.status == MemoryDreamRegressionGateStatus.Ready } ?: true)

    /** Global action boundaries change every chat, so the UI asks for a second confirmation. */
    open fun requiresConfirmation(proposal: MemoryDreamProposal): Boolean =
        proposal.scope == MemoryDreamProposalScope.GlobalBoundary

    open fun decisionStarted(state: MemoryDreamFeedbackState, id: String, approve: Boolean): MemoryDreamFeedbackState =
        state.copy(
            decidingIds = state.decidingIds + id,
            approvingIds = if (approve) state.approvingIds + id else state.approvingIds - id,
            proposalErrors = state.proposalErrors - id,
        )

    open fun decisionFinished(state: MemoryDreamFeedbackState, id: String): MemoryDreamFeedbackState =
        state.copy(decidingIds = state.decidingIds - id, approvingIds = state.approvingIds - id)

    open fun decisionSucceeded(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        approve: Boolean,
        response: MemoryDreamProposalDecisionResponse,
    ): MemoryDreamFeedbackState {
        val remaining = state.proposals.filterNot { it.id == proposal.id }
        val applied = response.appliedRun
        val status = if (approve && applied != null && state.status != null) {
            state.status.copy(
                last = applied,
                history = listOf(applied) + state.status.history.filterNot { it.id == applied.id },
            )
        } else {
            state.status
        }
        return state.copy(
            proposals = remaining,
            status = status,
            decidingIds = state.decidingIds - proposal.id.raw,
            approvingIds = state.approvingIds - proposal.id.raw,
            proposalErrors = state.proposalErrors - proposal.id.raw,
            proposalsRevision = state.proposalsRevision + 1,
        )
    }

    open fun decisionFailed(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        error: MemoryDreamProposalError,
    ): MemoryDreamFeedbackState = state.copy(
        decidingIds = state.decidingIds - proposal.id.raw,
        approvingIds = state.approvingIds - proposal.id.raw,
        proposalErrors = state.proposalErrors + (proposal.id.raw to error),
    )

    open fun classifyConflict(proposal: MemoryDreamProposal): MemoryDreamProposalError =
        if (proposal.regression != null) MemoryDreamProposalError.GateConflict else MemoryDreamProposalError.Conflict

    open fun classifyDecisionFailure(proposal: MemoryDreamProposal, failure: Throwable): MemoryDreamProposalError = when (failure) {
        is MemoryDreamProposalConflictException -> classifyConflict(proposal)
        is MemoryDreamProposalDeniedException -> MemoryDreamProposalError.Denied
        is MemoryDreamProposalForbiddenException -> MemoryDreamProposalError.Forbidden
        is HubFailure -> when (failure.status) {
            409 -> classifyConflict(proposal)
            422 -> MemoryDreamProposalError.Denied
            403 -> MemoryDreamProposalError.Forbidden
            else -> MemoryDreamProposalError.Failed
        }
        else -> MemoryDreamProposalError.Failed
    }

    /** 404 / 405 on a decision means the hub lacks the proposals route; the section hides without an error. */
    open fun isDecisionUnsupported(failure: Throwable): Boolean =
        failure is UnsupportedOperationException ||
            (failure is HubFailure && (failure.status == 404 || failure.status == 405))

    /** 403 / 404 / 405 when reading suggestions means unsupported; the section hides without an error. */
    open fun isReadUnsupported(failure: Throwable): Boolean =
        failure is UnsupportedOperationException ||
            (failure is HubFailure && (failure.status == 403 || failure.status == 404 || failure.status == 405))

    open fun proposalsLoaded(
        state: MemoryDreamFeedbackState,
        response: MemoryDreamProposalsResponse,
    ): MemoryDreamFeedbackState {
        val changed = state.proposals != response.proposals ||
            state.regressionCount != response.regressionCount ||
            !state.proposalsSupported
        val presentIds = response.proposals.mapTo(HashSet()) { it.id.raw }
        return state.copy(
            proposals = response.proposals,
            regressionCount = response.regressionCount,
            proposalsSupported = true,
            proposalErrors = state.proposalErrors.filterKeys { it in presentIds },
            proposalsRevision = if (changed) state.proposalsRevision + 1 else state.proposalsRevision,
        )
    }

    open fun proposalsUnsupported(state: MemoryDreamFeedbackState): MemoryDreamFeedbackState = state.copy(
        proposals = emptyList(),
        regressionCount = 0,
        proposalErrors = emptyMap(),
        proposalsSupported = false,
        proposalsRevision = state.proposalsRevision + 1,
    )

    open fun statusUnsupported(state: MemoryDreamFeedbackState): MemoryDreamFeedbackState = state.copy(
        status = null,
        readFailed = false,
        proposals = emptyList(),
        regressionCount = 0,
        proposalErrors = emptyMap(),
        proposalsSupported = false,
        proposalsRevision = state.proposalsRevision + 1,
    )

    open fun scopeOf(raw: String): MemoryDreamProposalScope = MemoryDreamProposalScope.of(raw)
    open fun statusOf(raw: String): MemoryDreamProposalStatus = MemoryDreamProposalStatus.of(raw)
    open fun entityKindOf(raw: String): MemoryDreamProposalEntityKind = MemoryDreamProposalEntityKind.of(raw)
    open fun langOf(raw: String): MemoryDreamProposalLang = MemoryDreamProposalLang.of(raw)
    open fun boundaryPatternOf(raw: String): MemoryDreamBoundaryPattern = MemoryDreamBoundaryPattern.of(raw)
    open fun gateStatusOf(raw: String): MemoryDreamRegressionGateStatus = MemoryDreamRegressionGateStatus.of(raw)

    /** Re-reads closed wire values; unknown future values stay Unknown(raw) and never fail the page. */
    /** A confirmation dialog stays valid only for the same scope, list revision and exact proposal snapshot. */
    open fun confirmationMatches(
        held: MemoryDreamConfirmation,
        state: MemoryDreamFeedbackState,
        live: MemoryDreamProposal,
    ): Boolean = held.scopeGeneration == scopeGeneration &&
        held.revision == state.proposalsRevision &&
        held.proposal == live &&
        live.scope == MemoryDreamProposalScope.GlobalBoundary

    open fun validateProposals(response: MemoryDreamProposalsResponse): MemoryDreamProposalsResponse? {
        val proposals = response.proposals.map { proposal ->
            proposal.copy(
                scope = scopeOf(proposal.scope.raw),
                status = statusOf(proposal.status.raw),
                entityKind = entityKindOf(proposal.entityKind.raw),
                lang = langOf(proposal.lang.raw),
                boundaryPattern = proposal.boundaryPattern?.let { boundaryPatternOf(it.raw) },
                regression = proposal.regression?.let { it.copy(status = gateStatusOf(it.status.raw)) },
            )
        }
        return response.copy(proposals = proposals)
    }
}

internal data class MemoryDreamConfirmation(
    val scopeGeneration: Long,
    val revision: Long,
    val proposal: MemoryDreamProposal,
)

/**
 * Holds one open global-boundary confirmation. It drops the confirmation as soon as the proposal disappears,
 * changes any field, changes list revision or the manager/owner scope changes, and rechecks the exact snapshot
 * again when the user confirms.
 */
internal class MemoryDreamConfirmationGate(private val policy: MemoryDreamProposalPolicy) {
    private var pending: MemoryDreamConfirmation? = null

    fun open(state: MemoryDreamFeedbackState, proposal: MemoryDreamProposal): MemoryDreamProposal? {
        if (!policy.requiresConfirmation(proposal)) return null
        pending = MemoryDreamConfirmation(policy.scopeGeneration, state.proposalsRevision, proposal)
        return current(state)
    }

    fun current(state: MemoryDreamFeedbackState): MemoryDreamProposal? {
        val held = pending ?: return null
        val live = state.proposals.firstOrNull { it.id.raw == held.proposal.id.raw }
        if (live == null || !policy.confirmationMatches(held, state, live)) {
            pending = null
            return null
        }
        return live
    }

    fun confirm(state: MemoryDreamFeedbackState): MemoryDreamProposal? {
        val live = current(state) ?: return null
        if (live.status != MemoryDreamProposalStatus.Pending || !policy.approvalAllowed(live)) {
            pending = null
            return null
        }
        pending = null
        return live
    }

    fun clear() {
        pending = null
    }
}

internal class MemoryDreamFeedbackModel(
    private val management: AssistantManagement,
    internal val policy: MemoryDreamProposalPolicy = MemoryDreamProposalPolicy(),
) {
    private val mutable = MutableStateFlow(MemoryDreamFeedbackState())
    val state = mutable.asStateFlow()
    private val requests = Mutex()
    private val stateLock = Any()
    private var boundScope: String? = null
    private var watchEpoch = 0L

    private data class DecisionStart(val proposal: MemoryDreamProposal, val generation: Long)

    /**
     * Binds the current manager and owner scope. Switching to another scope immediately clears old proposals,
     * pending decisions and errors, and invalidates every response still in flight for the previous scope.
     */
    fun bindScope(scope: String) {
        synchronized(stateLock) {
            if (boundScope == scope) return
            val first = boundScope == null
            boundScope = scope
            if (!first) {
                policy.resetScope()
                mutable.value = policy.scopeReset(mutable.value)
            }
        }
    }

    fun setVisible(visible: Boolean) {
        synchronized(stateLock) {
            if (policy.pageVisible != visible) watchEpoch++
            policy.setVisible(visible)
        }
    }

    suspend fun watch() {
        val epoch = synchronized(stateLock) { watchEpoch }
        while (policy.allowsWatch() && epoch == watchEpoch) {
            val keepWatching = load()
            if (!keepWatching || !policy.allowsWatch() || epoch != watchEpoch) break
            delay(5.seconds)
        }
    }

    suspend fun load(): Boolean = requests.withLock {
        if (!policy.allowsWatch()) return@withLock false
        val token = policy.beginLoad()
        val generation = policy.scopeGeneration
        val status = try {
            management.memoryDreams()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            if (policy.isLoadCurrent(token, generation)) {
                synchronized(stateLock) {
                    if (policy.isLoadCurrent(token, generation)) mutable.value = mutable.value.copy(readFailed = true)
                }
            }
            return@withLock true
        }
        currentCoroutineContext().ensureActive()
        if (!policy.isLoadCurrent(token, generation)) return@withLock status != null
        if (status == null) {
            synchronized(stateLock) {
                if (policy.isLoadCurrent(token, generation)) mutable.value = policy.statusUnsupported(mutable.value)
            }
            return@withLock false
        }
        synchronized(stateLock) {
            if (policy.isLoadCurrent(token, generation)) mutable.value = mutable.value.copy(status = status, readFailed = false)
        }
        loadProposals(token, generation)
        true
    }

    private suspend fun loadProposals(token: Long, generation: Long) {
        if (!mutable.value.proposalsSupported) return
        val response = try {
            management.memoryDreamProposals()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            if (!policy.isLoadCurrent(token, generation)) return
            if (policy.isReadUnsupported(failure)) {
                synchronized(stateLock) {
                    if (policy.isLoadCurrent(token, generation)) mutable.value = policy.proposalsUnsupported(mutable.value)
                }
            }
            return
        }
        currentCoroutineContext().ensureActive()
        applyProposals(response, token, generation)
    }

    private suspend fun refreshProposals() {
        val token = policy.beginLoad()
        val generation = policy.scopeGeneration
        val response = try {
            management.memoryDreamProposals()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            if (!policy.isLoadCurrent(token, generation)) return
            if (policy.isReadUnsupported(failure)) {
                synchronized(stateLock) {
                    if (policy.isLoadCurrent(token, generation)) mutable.value = policy.proposalsUnsupported(mutable.value)
                }
            }
            return
        }
        currentCoroutineContext().ensureActive()
        applyProposals(response, token, generation)
    }

    private fun applyProposals(response: MemoryDreamProposalsResponse?, token: Long, generation: Long) {
        if (!policy.isLoadCurrent(token, generation)) return
        if (response == null) {
            synchronized(stateLock) {
                if (policy.isLoadCurrent(token, generation)) mutable.value = policy.proposalsUnsupported(mutable.value)
            }
            return
        }
        val validated = try {
            policy.validateProposals(response)
        } catch (_: Exception) {
            null
        }
        if (!policy.isLoadCurrent(token, generation)) return
        synchronized(stateLock) {
            if (!policy.isLoadCurrent(token, generation)) return
            mutable.value = if (validated == null) policy.proposalsUnsupported(mutable.value)
            else policy.proposalsLoaded(mutable.value, validated)
        }
    }

    suspend fun approve(id: String, expected: MemoryDreamProposal? = null) = decide(id, approve = true, expected = expected)

    suspend fun reject(id: String, expected: MemoryDreamProposal? = null) = decide(id, approve = false, expected = expected)

    private suspend fun decide(id: String, approve: Boolean, expected: MemoryDreamProposal? = null) {
        val start = synchronized(stateLock) {
            val current = mutable.value
            val proposal = current.proposals.firstOrNull { it.id.raw == id } ?: return
            if (expected != null && proposal != expected) return
            if (!policy.canStartDecision(current, proposal, approve)) return
            policy.invalidateLoads()
            mutable.value = policy.decisionStarted(current, id, approve)
            DecisionStart(proposal, policy.scopeGeneration)
        }
        var settled = false
        try {
            val response = if (approve) management.approveMemoryDreamProposal(id) else management.rejectMemoryDreamProposal(id)
            currentCoroutineContext().ensureActive()
            if (policy.scopeGeneration != start.generation) return
            synchronized(stateLock) {
                if (policy.scopeGeneration == start.generation) {
                    mutable.value = if (response == null) {
                        policy.proposalsUnsupported(mutable.value)
                    } else {
                        policy.decisionSucceeded(mutable.value, start.proposal, approve, response)
                    }
                }
            }
            settled = true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            if (policy.scopeGeneration == start.generation) {
                synchronized(stateLock) {
                    if (policy.scopeGeneration == start.generation) {
                        mutable.value = if (policy.isDecisionUnsupported(failure)) {
                            policy.proposalsUnsupported(mutable.value)
                        } else {
                            policy.decisionFailed(
                                mutable.value,
                                start.proposal,
                                policy.classifyDecisionFailure(start.proposal, failure),
                            )
                        }
                    }
                }
                settled = true
            }
        } finally {
            if (policy.scopeGeneration == start.generation) {
                synchronized(stateLock) {
                    if (policy.scopeGeneration == start.generation) {
                        mutable.value = policy.decisionFinished(mutable.value, id)
                    }
                }
            }
        }
        // Every settled decision rereads the authoritative list once; a failed decision is never replayed.
        if (settled && policy.scopeGeneration == start.generation && mutable.value.proposalsSupported) {
            refreshProposals()
        }
    }

    suspend fun undo(id: String) {
        if (state.value.undoing != null || state.value.run(id)?.change?.undo != MemoryDreamUndo.Available) return
        val generation = policy.scopeGeneration
        synchronized(stateLock) {
            if (policy.scopeGeneration == generation) {
                mutable.value = mutable.value.copy(undoing = id, undoFailed = null)
            }
        }
        try {
            requests.withLock {
                val status = management.undoMemoryDream(id)
                currentCoroutineContext().ensureActive()
                if (policy.scopeGeneration == generation) {
                    synchronized(stateLock) {
                        if (policy.scopeGeneration == generation) {
                            mutable.value = mutable.value.copy(status = status, readFailed = false)
                        }
                    }
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            if (policy.scopeGeneration == generation) {
                synchronized(stateLock) {
                    if (policy.scopeGeneration == generation) mutable.value = mutable.value.copy(undoFailed = id)
                }
            }
        } finally {
            if (policy.scopeGeneration == generation) {
                synchronized(stateLock) {
                    if (policy.scopeGeneration == generation) mutable.value = mutable.value.copy(undoing = null)
                }
            }
        }
    }
}

internal fun memoryDreamConversation(href: String): HubPage.Conversation? {
    if (!href.startsWith("/persona/")) return null
    val page = HubLinks.page("persona://open$href", emptyList()) as? HubPage.Conversation ?: return null
    return page.takeIf { !it.machineId.isNullOrBlank() && !it.sessionId.isNullOrBlank() }
}

internal fun openMemoryDreamConversation(page: HubPage.Conversation, group: String?, open: (SessionKey) -> Unit) {
    val machine = GroupKeys.machine(page.machineId ?: return, group)
    val session = page.sessionId ?: return
    page.managerId?.let { AssistantManagerChoice.noteItem(listOf("assistant", "conversations", session), it) }
    page.itemId?.let { MessageJumps.request(machine, session, it) }
    open(SessionKey(machine, session))
}

internal fun LazyListScope.memoryDreamOverview(
    feedback: MemoryDreamFeedbackState,
    refresh: () -> Unit,
    openHistory: () -> Unit,
    openRun: (String) -> Unit,
) {
    if (feedback.readFailed) item("memory-dream-read-failed") {
        JNotice(stringResource(R.string.assistant_memory_dream_unavailable), actionLabel = stringResource(R.string.assistant_settings_retry), onAction = refresh)
    }
    val status = feedback.status ?: return
    item("memory-dream-current") {
        val current = status.current
        val title = when (current.state) {
            MemoryDreamPhase.Off -> R.string.assistant_memory_dream_off
            MemoryDreamPhase.Waiting -> R.string.assistant_memory_dream_waiting
            MemoryDreamPhase.Running -> R.string.assistant_memory_dream_running
            is MemoryDreamPhase.Unknown -> R.string.assistant_memory_dream_unknown
        }
        val reason = memoryDreamReason(current.reason)
        val next = conversationTime(parseTime(current.nextAt), currentLocale)
        JGroupItem(GroupPosition.Single, modifier = Modifier.padding(top = Tokens.Space.s)) {
            JRow(stringResource(title), modifier = Modifier.testTag("memory-dream-current").semantics { liveRegion = LiveRegionMode.Polite },
                subtitle = if (next != null) stringResource(R.string.assistant_memory_dream_next, reason.orEmpty(), next) else reason,
                subtitleLines = Int.MAX_VALUE, titleLines = Int.MAX_VALUE)
        }
    }
    item("memory-dream-last-heading") { JSectionHeader(stringResource(R.string.assistant_memory_dream_last)) }
    item("memory-dream-last-run") {
        JGroupItem(GroupPosition.Single) {
            if (status.last == null) JRow(stringResource(R.string.assistant_memory_dream_empty))
            else status.last?.let { MemoryDreamRunRow(it, openRun) }
        }
    }
    if (status.history.isNotEmpty()) item("memory-dream-history") {
        JGroupItem(GroupPosition.Single, modifier = Modifier.padding(top = Tokens.Space.s)) {
            JRow(stringResource(R.string.assistant_memory_dream_history), onClick = openHistory)
        }
    }
}

@Composable
internal fun MemoryDreamHistoryPage(feedback: MemoryDreamFeedbackState, onBack: () -> Unit, onOpenRun: (String) -> Unit) {
    val history = feedback.status?.history.orEmpty()
    JListPage(title = stringResource(R.string.assistant_memory_dream_history), onBack = onBack) {
        itemsIndexed(history, key = { _, run -> run.id.raw }) { index, run ->
            JGroupItem(GroupPosition.of(index, history.size)) { MemoryDreamRunRow(run, onOpenRun) }
        }
    }
}

@Composable
private fun MemoryDreamRunRow(run: MemoryDreamRun, open: (String) -> Unit) {
    val title = stringResource(memoryDreamStateLabel(run.state))
    val kind = when (run.kind) {
        MemoryDreamKind.Preferences -> R.string.assistant_memory_dream_preferences
        MemoryDreamKind.CommunicationStyle -> R.string.assistant_memory_dream_communication_style
        is MemoryDreamKind.Unknown -> null
    }?.let { stringResource(it) }
    val date = conversationTime(parseTime(run.finishedAt ?: run.startedAt), currentLocale)
    val summary = if (run.change?.sourceDeleted == true) stringResource(R.string.assistant_memory_dream_source_deleted)
    else run.change?.summary
    JRow(title, subtitle = listOfNotNull(kind, date, summary, memoryDreamReason(run.reason)).joinToString("\n"),
        subtitleLines = Int.MAX_VALUE, titleLines = Int.MAX_VALUE, onClick = run.change?.let { { open(run.id.raw) } })
}

@Composable
internal fun MemoryDreamRunPage(
    feedback: MemoryDreamFeedbackState,
    id: String?,
    onBack: () -> Unit,
    onOpenSource: (HubPage.Conversation) -> Unit,
    onUndo: (String) -> Unit,
) {
    val run = feedback.run(id)
    val change = run?.change
    var confirmUndo by remember(id) { mutableStateOf(false) }
    JListPage(title = stringResource(R.string.assistant_memory_dream_details), onBack = onBack) {
        if (run == null || change == null) {
            item("missing") { Caption(stringResource(R.string.assistant_memory_dream_missing)) }
            return@JListPage
        }
        if (change.sourceDeleted == true) {
            item("source-deleted") { Caption(stringResource(R.string.assistant_memory_dream_source_deleted)) }
        } else {
            change.summary?.takeIf(String::isNotBlank)?.let { summary -> item("summary") { Caption(summary) } }
            item("before") { MemoryDreamDiff(stringResource(R.string.assistant_memory_dream_before), change.before) }
            item("after") { MemoryDreamDiff(stringResource(R.string.assistant_memory_dream_after), change.after) }
        }
        val sources = change.sources.orEmpty().mapNotNull { source ->
            memoryDreamConversation(source.href)?.let { source to it }
        }
        if (sources.isNotEmpty()) {
            item("sources") { JSectionHeader(stringResource(R.string.assistant_memory_dream_sources)) }
            itemsIndexed(sources) { index, (source, page) ->
                JGroupItem(GroupPosition.of(index, sources.size)) {
                    val label = if (source.kind == MemoryDreamSourceKind.Message) R.string.assistant_memory_dream_source_message
                    else R.string.assistant_memory_dream_source_conversation
                    JRow(source.label?.takeIf(String::isNotBlank) ?: stringResource(label, index + 1), onClick = { onOpenSource(page) })
                }
            }
        }
        item("undo") {
            Column(Modifier.padding(top = Tokens.Space.m).semantics { liveRegion = LiveRegionMode.Polite }) {
                val undo = change.undo
                val feedbackLabel = when (undo) {
                    MemoryDreamUndo.Available -> when {
                        feedback.undoing == run.id.raw -> R.string.assistant_memory_dream_undo_pending
                        feedback.undoFailed == run.id.raw -> R.string.assistant_memory_dream_undo_failed
                        else -> null
                    }
                    MemoryDreamUndo.Undone -> R.string.assistant_memory_dream_undone
                    MemoryDreamUndo.Conflict -> R.string.assistant_memory_dream_undo_conflict
                    MemoryDreamUndo.Pending -> R.string.assistant_memory_dream_undo_pending
                    MemoryDreamUndo.Expired -> R.string.assistant_memory_dream_undo_expired
                    is MemoryDreamUndo.Unknown -> null
                }
                feedbackLabel?.let { Caption(stringResource(it)) }
                if (undo == MemoryDreamUndo.Available) {
                    JButton(stringResource(R.string.assistant_memory_dream_undo), { confirmUndo = true },
                        enabled = feedback.undoing == null, kind = JButtonKind.Secondary)
                }
            }
        }
    }
    if (confirmUndo && run != null && change?.undo == MemoryDreamUndo.Available) {
        JDialog(onDismiss = { confirmUndo = false }, title = stringResource(R.string.assistant_memory_dream_undo),
            text = stringResource(R.string.assistant_memory_dream_undo_confirm),
            confirm = stringResource(R.string.assistant_memory_dream_undo) to { confirmUndo = false; onUndo(run.id.raw) })
    }
}

@Composable
private fun MemoryDreamDiff(label: String, body: String?) {
    Column {
        JSectionHeader(label)
        SelectionContainer {
            Text(body?.takeIf(String::isNotBlank) ?: stringResource(R.string.assistant_memory_dream_no_text),
                modifier = Modifier.padding(horizontal = Tokens.Space.xs), style = PersonaTheme.type.body, color = PersonaTheme.palette.ink)
        }
    }
}

private fun memoryDreamStateLabel(state: MemoryDreamState) = when (state) {
    MemoryDreamState.NoChange -> R.string.assistant_memory_dream_no_change
    MemoryDreamState.Changed -> R.string.assistant_memory_dream_changed
    MemoryDreamState.Failed -> R.string.assistant_memory_dream_failed
    is MemoryDreamState.Unknown -> R.string.assistant_memory_dream_unknown
}

@Composable
private fun memoryDreamReason(reason: MemoryDreamReason?): String? = when (reason) {
    MemoryDreamReason.Disabled -> R.string.assistant_memory_dream_disabled
    MemoryDreamReason.NoConversation -> R.string.assistant_memory_dream_no_conversation
    MemoryDreamReason.ConversationBusy -> R.string.assistant_memory_dream_conversation_busy
    MemoryDreamReason.ComputerOffline -> R.string.assistant_memory_dream_computer_offline
    MemoryDreamReason.DailyLimit -> R.string.assistant_memory_dream_daily_limit
    MemoryDreamReason.NoInput -> R.string.assistant_memory_dream_no_input
    MemoryDreamReason.Checking -> R.string.assistant_memory_dream_checking
    MemoryDreamReason.Model -> R.string.assistant_memory_dream_model_failure
    MemoryDreamReason.Memory -> R.string.assistant_memory_dream_memory_failure
    MemoryDreamReason.Interrupted -> R.string.assistant_memory_dream_interrupted
    MemoryDreamReason.ComputerUpdate -> R.string.assistant_memory_dream_computer_update
    MemoryDreamReason.ChangedElsewhere -> R.string.assistant_memory_dream_changed_elsewhere
    is MemoryDreamReason.Unknown, null -> null
}?.let { stringResource(it) }
