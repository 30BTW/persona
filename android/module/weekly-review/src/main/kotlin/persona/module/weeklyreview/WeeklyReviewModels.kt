package persona.module.weeklyreview

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

/** How often a review in `preparing` is polled until ready or failed (matches web/iOS). */
internal const val PREPARING_POLL_MS = 2_000L

/** How often a review whose call is ringing or active is refreshed (matches web). */
internal const val CALL_POLL_MS = 5_000L

data class WeeklyReviewPresenterState(
    val review: WeeklyReview? = null,
    val loading: Boolean = true,
    val loadError: String? = null,
    val pickingKey: String? = null,
    val pickError: String? = null,
    val changingSlot: Boolean = false,
    val startingAgain: Boolean = false,
)

/**
 * Presenter state machine for a single weekly review: loads it, polls while `preparing` (when the module is active),
 * refreshes while a review call is ringing or answered, and submits meeting slot/document/skip/call picks with
 * stale-slot recovery.
 */
class WeeklyReviewPresenterModel(
    private val api: WeeklyReviewApi,
    private val manager: String? = null,
    private val preparingPollMs: Long = PREPARING_POLL_MS,
    private val callPollMs: Long = CALL_POLL_MS,
    private val errorMessage: (Throwable) -> String = { it.message ?: it.javaClass.simpleName },
) {
    private val mutableState = MutableStateFlow(WeeklyReviewPresenterState())
    val state: StateFlow<WeeklyReviewPresenterState> = mutableState.asStateFlow()

    /**
     * Follows review [id] until cancelled. While the review is `preparing` and [pollPreparing] is true, polls every
     * [preparingPollMs]. While a booked meeting's call is `ringing` or `answered` and [pollPreparing] is true,
     * refreshes every [callPollMs].
     */
    suspend fun follow(id: String, pollPreparing: Boolean) {
        mutableState.update { it.copy(loading = it.review?.id != id, loadError = null) }
        while (true) {
            val loaded = try {
                api.getReview(id, manager)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                mutableState.update { it.copy(loading = false, loadError = errorMessage(error)) }
                return
            }
            mutableState.update { current ->
                val sameReview = current.review?.id == loaded.id
                current.copy(
                    review = loaded,
                    loading = false,
                    loadError = null,
                    changingSlot = if (sameReview && current.review?.meeting == loaded.meeting) current.changingSlot else false,
                )
            }
            if (!pollPreparing) return
            val waitMs = when {
                loaded.state == WeeklyReviewState.Preparing -> preparingPollMs
                loaded.meeting?.call == WeeklyReviewMeetingCall.Ringing ||
                    loaded.meeting?.call == WeeklyReviewMeetingCall.Answered -> callPollMs
                else -> return
            }
            delay(waitMs)
        }
    }

    /** Submits a meeting choice (slot, document, skip, or call). On failure, reloads the review for fresh slots. */
    suspend fun pickMeeting(pick: WeeklyReviewMeetingPick, key: String) {
        val current = mutableState.value
        val id = current.review?.id ?: return
        if (current.pickingKey != null) return
        mutableState.update { it.copy(pickingKey = key, pickError = null) }
        try {
            val updated = api.pickMeeting(id, pick, manager)
            mutableState.update { it.copy(review = updated, pickingKey = null, pickError = null, changingSlot = false) }
        } catch (cancelled: CancellationException) {
            mutableState.update { it.copy(pickingKey = null) }
            throw cancelled
        } catch (error: Exception) {
            mutableState.update { it.copy(pickingKey = null, pickError = errorMessage(error)) }
            // A time taken meanwhile (409) or server error: refresh offered slots.
            val refreshed = try {
                api.getReview(id, manager)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                null
            }
            if (refreshed != null) {
                mutableState.update { it.copy(review = refreshed) }
            }
        }
    }

    fun setChangingSlot(changing: Boolean) {
        mutableState.update { it.copy(changingSlot = changing, pickError = null) }
    }

    /** Starts a fresh preparation for the current week (used from the failed state's "Try again"). */
    suspend fun tryAgain(): WeeklyReview? {
        if (mutableState.value.startingAgain) return null
        mutableState.update { it.copy(startingAgain = true, loadError = null) }
        return try {
            val started = api.startReview(manager)
            mutableState.update { it.copy(review = started, loading = false, startingAgain = false) }
            started
        } catch (cancelled: CancellationException) {
            mutableState.update { it.copy(startingAgain = false) }
            throw cancelled
        } catch (error: Exception) {
            mutableState.update { it.copy(startingAgain = false, loadError = errorMessage(error)) }
            null
        }
    }
}

data class WeeklyReviewSettingsState(
    val settings: WeeklyReviewSettings? = null,
    val reviews: List<WeeklyReviewSummary>? = null,
    val loading: Boolean = true,
    val loadError: String? = null,
    val saving: Boolean = false,
    val saveError: String? = null,
    val starting: Boolean = false,
)

/**
 * State machine for Settings › Weekly Review: loads settings (when active) and retained review history in parallel,
 * applies optimistic updates with rollback on failure, and starts on-demand weekly reviews.
 */
class WeeklyReviewSettingsModel(
    private val api: WeeklyReviewApi,
    private val manager: String? = null,
    private val errorMessage: (Throwable) -> String = { it.message ?: it.javaClass.simpleName },
) {
    private val mutableState = MutableStateFlow(WeeklyReviewSettingsState())
    val state: StateFlow<WeeklyReviewSettingsState> = mutableState.asStateFlow()

    suspend fun load(active: Boolean) {
        mutableState.update { it.copy(loading = true, loadError = null) }
        try {
            coroutineScope {
                val listDeferred = async { api.listReviews(manager) }
                val settingsDeferred = if (active) async { api.getSettings(manager) } else null
                val list = listDeferred.await()
                val settings = settingsDeferred?.await()
                mutableState.update {
                    it.copy(
                        settings = settings,
                        reviews = list.reviews,
                        loading = false,
                        loadError = null,
                    )
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            mutableState.update { it.copy(loading = false, loadError = errorMessage(error)) }
        }
    }

    /** Optimistically displays [next] immediately and reconciles with the hub; rolls back on error. */
    suspend fun save(next: WeeklyReviewSettings) {
        val current = mutableState.value
        val before = current.settings ?: return
        if (current.saving || next == before) return
        mutableState.update { it.copy(settings = next, saving = true, saveError = null) }
        try {
            val saved = api.putSettings(next, manager)
            mutableState.update { it.copy(settings = saved, saving = false, saveError = null) }
        } catch (cancelled: CancellationException) {
            mutableState.update { it.copy(settings = before, saving = false) }
            throw cancelled
        } catch (error: Exception) {
            mutableState.update { it.copy(settings = before, saving = false, saveError = errorMessage(error)) }
        }
    }

    /** Starts a review for the last seven days and returns its id so the caller can open the presenter. */
    suspend fun startReview(): String? {
        if (mutableState.value.starting) return null
        mutableState.update { it.copy(starting = true, saveError = null) }
        return try {
            val started = api.startReview(manager)
            val summary = WeeklyReviewSummary(
                id = started.id,
                rawState = started.rawState,
                from = started.from,
                to = started.to,
                version = started.version,
                title = started.title,
                updatedAt = started.updatedAt,
            )
            mutableState.update { current ->
                val merged = listOf(summary) + current.reviews.orEmpty().filterNot { it.id == summary.id }
                current.copy(reviews = merged, starting = false, saveError = null)
            }
            started.id
        } catch (cancelled: CancellationException) {
            mutableState.update { it.copy(starting = false) }
            throw cancelled
        } catch (error: Exception) {
            mutableState.update { it.copy(starting = false, saveError = errorMessage(error)) }
            null
        }
    }
}

/** Helper to launch a follow loop cleanly from a Composable coroutine scope. */
internal fun CoroutineScope.followReview(
    model: WeeklyReviewPresenterModel,
    id: String,
    pollPreparing: Boolean,
): Job = launch {
    if (isActive) model.follow(id, pollPreparing)
}
