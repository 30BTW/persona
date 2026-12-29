package persona.core.domain.navigation

import persona.core.contracts.Session
import persona.core.contracts.SessionKey

/**
 * Pure state machine for the opt-in Android compact-phone **Chats first** trial (#49077, aligned with iOS
 * `PhoneBarOrder` and `PhoneChatResume` in #42803 / #43491).
 *
 * Keeps the fixed ends (`assistant` / `more`) outside the editable middle slots, caps visible middle shortcuts
 * at [CAPACITY] (4), preserves unavailable or hidden entries in their original relative order, and honors a
 * separate Messages placement without mutating shared sidebar or regular-layout navigation preferences.
 */
data class PhoneBarOrder(
    val all: List<String>,
    val available: Set<String>,
    val messages: Boolean,
) {
    val visible: List<String>
        get() = all.asSequence().filter { it in available }.take(CAPACITY).toList()

    fun canMove(id: String): Boolean =
        id != ASSISTANT_ID && id != MORE_ID && id != MESSAGES_ID && id in available

    /**
     * Returns an updated [PhoneBarOrder] with [id] placed at [index] among the visible middle shortcuts, or removed
     * when [index] is null. Returns null when the move is not permitted or makes no change.
     *
     * Absent IDs and unshown tail entries remain in their original positions, matching iOS `PhoneBarOrder.place`.
     */
    fun placed(id: String, index: Int?): PhoneBarOrder? {
        if (!canMove(id)) return null
        val before = visible
        val next = before.filter { it != id }.toMutableList()
        if (index != null) {
            if (next.size >= CAPACITY) return null
            next.add(index.coerceIn(0, next.size), id)
        }
        if (before == next) return null
        val result = ArrayList<String>(all.size + 1)
        val queue = next.iterator()
        for (key in all) {
            if (key in before) {
                if (queue.hasNext()) result.add(queue.next())
            } else if (key != id) {
                result.add(key)
            }
        }
        while (queue.hasNext()) result.add(queue.next())
        return copy(all = result)
    }

    companion object {
        const val CAPACITY: Int = 4
        const val ASSISTANT_ID: String = "assistant"
        const val MORE_ID: String = "more"
        const val AGENTS_ID: String = "agents"
        const val MESSAGES_ID: String = "messages"

        fun create(ordered: List<String>, available: Set<String>, messages: Boolean): PhoneBarOrder {
            val seen = LinkedHashSet<String>()
            val cleaned = ordered.filterTo(ArrayList(ordered.size)) { id ->
                id != ASSISTANT_ID && id != MORE_ID && seen.add(id)
            }
            val base = PhoneBarOrder(cleaned, available, messages)
            if (messages && MESSAGES_ID in available && MESSAGES_ID !in base.visible) {
                cleaned.removeAll { it == MESSAGES_ID }
                cleaned.add(0, MESSAGES_ID)
                return PhoneBarOrder(cleaned, available, messages)
            }
            return base
        }

        /**
         * Resolves a drop slot index (`0..others`) for a dragged shortcut relative to the bottom strip bounds
         * (`stripLeft..stripRight`, `stripTop..stripBottom`), or null when the pointer is outside the snap band.
         */
        fun slotAt(
            x: Float,
            y: Float,
            stripLeft: Float,
            stripTop: Float,
            stripRight: Float,
            stripBottom: Float,
            snapDistance: Float,
            cellWidth: Float,
            others: Int,
            rtl: Boolean,
        ): Int? {
            val stripWidth = stripRight - stripLeft
            if (stripWidth <= 0f || cellWidth <= 0f) return null
            if (y < stripTop - snapDistance || y > stripBottom + snapDistance) return null
            val midX = (stripLeft + stripRight) / 2f
            val distance = (x - midX) * if (rtl) -1f else 1f
            val center = others / 2f
            val raw = kotlin.math.round(distance / cellWidth + center).toInt()
            return raw.coerceIn(0, others.coerceAtLeast(0))
        }
    }
}

/**
 * Pairing- and assistant-scoped identity for Chats-first resumption and shortcut-bar storage.
 * A different pairing or assistant always gets an isolated choice and shortcut bar.
 */
data class PhoneChatScope(
    val pairingScope: String,
    val assistant: String,
) {
    val suffix: String
        get() = "${pairingScope.length}.$pairingScope.$assistant"

    val choiceKey: String
        get() = "phoneChats.choice.$suffix"

    val barKey: String
        get() = "phoneChats.bar.$suffix"

    fun readingOwner(otherAssistant: String? = null): String {
        val target = otherAssistant?.takeIf(String::isNotBlank) ?: assistant
        return PhoneChatScope(pairingScope, target).suffix
    }
}

/**
 * Last explicit conversation choice in the Chats-first trial.
 * - [Main]: no saved choice (or explicitly on Main Chat); opens Main Chat.
 * - [Starter]: explicit empty choice (new-chat starter page), must not auto-jump to Main Chat on refresh.
 * - [Conversation]: explicit non-main conversation key.
 */
sealed interface PhoneChatChoice {
    data object Main : PhoneChatChoice
    data object Starter : PhoneChatChoice
    data class Conversation(val key: SessionKey) : PhoneChatChoice

    fun serialize(): String? = when (this) {
        Main -> null
        Starter -> ""
        is Conversation -> key.path
    }

    companion object {
        fun parse(saved: String?): PhoneChatChoice = when {
            saved == null -> Main
            saved.isEmpty() -> Starter
            else -> parseSessionKey(saved)?.let(::Conversation) ?: Main
        }

        internal fun parseSessionKey(path: String): SessionKey? {
            val slash = path.indexOf('/')
            if (slash <= 0 || slash == path.lastIndex) return null
            val machineId = path.substring(0, slash)
            val sessionId = path.substring(slash + 1)
            if (machineId.isBlank() || sessionId.isBlank()) return null
            return SessionKey(machineId, sessionId)
        }
    }
}

/**
 * Outcome of evaluating whether a restored or explicitly opened conversation is still valid against a live snapshot.
 * Partial or offline lists must not trigger [FallbackToMain].
 */
sealed interface PhoneChatReconcile {
    data object Keep : PhoneChatReconcile
    data class Persist(val choice: PhoneChatChoice) : PhoneChatReconcile
    data object FallbackToMain : PhoneChatReconcile
}

/** Pure acceptance and reconciliation rules for Chats-first conversation resumption (iOS `PhoneChatResume`). */
object PhoneChatResumptionRules {
    private const val SIDE_CHAT_ORIGIN = "aside"

    /**
     * Whether [session] is eligible to be resumed or persisted as a Chats-first conversation for [activeAssistant].
     * Archived, deleted, unlisted, side-chat, space-scoped, or non-assistant sessions are excluded.
     */
    fun accepts(
        session: Session,
        activeAssistant: String,
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ): Boolean {
        if (!session.assistant) return false
        if (session.archived || session.deleted || session.unlisted || session.origin?.trim() == SIDE_CHAT_ORIGIN) return false
        if (!session.space.isNullOrBlank() || session.isHealth) return false
        if (!backgroundSupervisor.isNullOrBlank() && session.sessionId == backgroundSupervisor) return false
        val owner = session.manager?.takeIf(String::isNotBlank) ?: defaultAssistant
        return owner == activeAssistant
    }

    /**
     * Reconciles a pending restoration ([restoring]) or explicit open ([awaitingRow]) once a session row arrives.
     *
     * - If [awaitingRow] is present and matches [current]: an explicit open never auto-falls back; once its row
     *   arrives and is accepted (or equals [mainSession]), persist it.
     * - If [restoring] is present and matches [current]: if the row is explicitly deleted or rejected by [accepts],
     *   fall back to Main Chat. If [row] is null (partial/offline list), keep the restored conversation.
     */
    fun reconcile(
        current: SessionKey?,
        restoring: SessionKey?,
        awaitingRow: SessionKey?,
        mainSession: SessionKey?,
        row: Session?,
        confirmedDeletedOrMissing: Boolean,
        activeAssistant: String,
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ): PhoneChatReconcile {
        val target = restoring ?: awaitingRow ?: return PhoneChatReconcile.Keep
        if (current != target) return PhoneChatReconcile.Keep
        if (awaitingRow == target) {
            if (target == mainSession) return PhoneChatReconcile.Persist(PhoneChatChoice.Main)
            if (row == null) return PhoneChatReconcile.Keep
            return if (accepts(row, activeAssistant, defaultAssistant, backgroundSupervisor)) {
                PhoneChatReconcile.Persist(PhoneChatChoice.Conversation(target))
            } else {
                PhoneChatReconcile.Keep
            }
        }
        // Restoring path: fall back only on positive proof that the conversation is gone or ineligible.
        if (confirmedDeletedOrMissing) return PhoneChatReconcile.FallbackToMain
        if (row == null) return PhoneChatReconcile.Keep
        if (target == mainSession) return PhoneChatReconcile.Keep
        return if (!accepts(row, activeAssistant, defaultAssistant, backgroundSupervisor)) {
            PhoneChatReconcile.FallbackToMain
        } else {
            PhoneChatReconcile.Keep
        }
    }
}
