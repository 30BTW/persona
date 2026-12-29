package persona.feature.assistant

import android.content.Context
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.navigation.PhoneChatChoice
import persona.core.domain.navigation.PhoneChatReconcile
import persona.core.domain.navigation.PhoneChatResumptionRules
import persona.core.domain.navigation.PhoneChatScope

/**
 * Device-local persistence for the compact-phone **Chats first** trial (#49077, aligned with iOS
 * `PhoneChatResume` #42803 / #43491).
 *
 * Stored under its own `SharedPreferences("persona-phone-chats")` file so it never rewrites regular-layout
 * `ShellPosition`, `SidebarNavigation`, or server preferences. Turning the trial off leaves all saved state
 * intact and lets the shell return to its previous layout without data loss.
 */
class PhoneChatResumeStore(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun readChoice(scope: PhoneChatScope): PhoneChatChoice {
        val raw = try {
            prefs.getString(scope.choiceKey, null)
        } catch (_: ClassCastException) {
            null
        }
        return PhoneChatChoice.parse(raw)
    }

    fun writeChoice(scope: PhoneChatScope, choice: PhoneChatChoice) {
        val value = choice.serialize()
        prefs.edit().apply {
            if (value == null) remove(scope.choiceKey) else putString(scope.choiceKey, value)
        }.apply()
    }

    /**
     * Reads the phone-only shortcut bar order for [scope].
     * Returns null when this phone has never saved a custom bar order for [scope] (caller inherits defaults).
     * Returns an empty list when the user explicitly saved an empty middle bar.
     */
    fun readBar(scope: PhoneChatScope): List<String>? {
        if (!prefs.contains(scope.barKey)) return null
        val raw = try {
            prefs.getString(scope.barKey, null)
        } catch (_: ClassCastException) {
            null
        } ?: return null
        if (raw.isEmpty()) return emptyList()
        return raw.split(BAR_SEPARATOR).filter { it.isNotEmpty() }
    }

    fun writeBar(scope: PhoneChatScope, order: List<String>) {
        prefs.edit().putString(scope.barKey, order.joinToString(BAR_SEPARATOR)).apply()
    }

    companion object {
        private const val PREFS_NAME = "persona-phone-chats"
        private const val BAR_SEPARATOR = "\u001F"
    }
}

/**
 * Session-level coordinator bridging [PhoneChatResumeStore] with `AssistantScreen` and `PersonaShell`.
 *
 * Guarantees:
 * - No saved choice -> starts in Main Chat.
 * - Saved conversation / starter -> resumes for the same `(pairingScope, assistant)` only.
 * - Explicit direct open (deep link, notification, user pick) cancels any in-flight restoration and takes precedence.
 * - Partial or offline snapshot never falsely falls back to Main Chat; fallback requires explicit deletion/archive/unlisted proof.
 */
class PhoneChatResumeController(
    private val store: PhoneChatResumeStore,
) {
    var scope: PhoneChatScope? by mutableStateOf(null)
        private set

    var choice: PhoneChatChoice by mutableStateOf(PhoneChatChoice.Main)
        private set

    var bar: List<String>? by mutableStateOf(null)
        private set

    var restoring: SessionKey? = null
        private set

    var awaitingRow: SessionKey? = null
        private set

    private var applying = false
    private var pendingProgrammaticChoice: PhoneChatChoice? = null

    fun bind(next: PhoneChatScope) {
        if (scope == next) return
        scope = next
        choice = store.readChoice(next)
        bar = store.readBar(next)
        restoring = null
        awaitingRow = null
        pendingProgrammaticChoice = null
    }

    /**
     * Resolves the initial conversation target for [next] when entering or switching pairing/assistant in Chats-first
     * mode. Returns `null` when the starter should stay open or Main Chat is not known yet.
     */
    fun resume(
        next: PhoneChatScope,
        mainSession: SessionKey?,
        conversations: List<Session>,
        deletedKeys: Set<SessionKey> = emptySet(),
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ): PhoneChatChoice {
        bind(next)
        return when (val saved = choice) {
            PhoneChatChoice.Main -> {
                restoring = null
                PhoneChatChoice.Main
            }
            PhoneChatChoice.Starter -> {
                restoring = null
                PhoneChatChoice.Starter
            }
            is PhoneChatChoice.Conversation -> {
                restoring = saved.key
                val row = conversations.firstOrNull { it.key == saved.key }
                val gone = saved.key in deletedKeys ||
                    (row != null && !PhoneChatResumptionRules.accepts(row, next.assistant, defaultAssistant, backgroundSupervisor))
                if (gone) {
                    returnToMain(next)
                    PhoneChatChoice.Main
                } else {
                    // A partial or offline list is not proof that the conversation disappeared.
                    saved
                }
            }
        }
    }

    /** Records an explicit user or deep-link selection, cancelling any pending restoration. */
    fun noteExplicitSelection(
        target: SessionKey?,
        expectedScope: PhoneChatScope,
        mainSession: SessionKey?,
        conversations: List<Session>,
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ) {
        if (applying) return
        if (scope != expectedScope) bind(expectedScope)
        pendingProgrammaticChoice = null
        restoring = null
        awaitingRow = null
        if (target == null) {
            record(PhoneChatChoice.Starter, expectedScope)
            return
        }
        if (target == mainSession) {
            record(PhoneChatChoice.Main, expectedScope)
            return
        }
        val row = conversations.firstOrNull { it.key == target }
        if (row != null) {
            if (PhoneChatResumptionRules.accepts(row, expectedScope.assistant, defaultAssistant, backgroundSupervisor)) {
                record(PhoneChatChoice.Conversation(target), expectedScope)
            }
        } else {
            // Direct open preceded the local list: wait for its row before persisting, never auto-falling back.
            awaitingRow = target
        }
    }

    /**
     * Marks a programmatic selection applied by [resume] or fallback so the subsequent composition observer
     * (`LaunchedEffect(ctx.active, ...)`) does not treat it as an explicit user pick and clear [restoring].
     */
    fun markProgrammaticApply(target: PhoneChatChoice) {
        pendingProgrammaticChoice = target
    }

    /**
     * Observes active conversation state changes from Compose effects without clearing [restoring] for the
     * conversation currently undergoing restoration against a partial or offline snapshot.
     */
    fun observeActiveSelection(
        target: SessionKey?,
        expectedScope: PhoneChatScope,
        mainSession: SessionKey?,
        conversations: List<Session>,
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ) {
        if (applying) return
        val programmatic = pendingProgrammaticChoice
        if (programmatic != null) {
            val matches = when (programmatic) {
                PhoneChatChoice.Main -> target == mainSession
                PhoneChatChoice.Starter -> target == null
                is PhoneChatChoice.Conversation -> target == programmatic.key
            }
            pendingProgrammaticChoice = null
            if (matches) return
        }
        if (target != null && scope == expectedScope && restoring == target) {
            return
        }
        noteExplicitSelection(
            target = target,
            expectedScope = expectedScope,
            mainSession = mainSession,
            conversations = conversations,
            defaultAssistant = defaultAssistant,
            backgroundSupervisor = backgroundSupervisor,
        )
    }

    /** Reconciles [current] against updated [conversations] / [deletedKeys]. Returns true if caller should fall back to Main Chat. */
    fun reconcile(
        current: SessionKey?,
        mainSession: SessionKey?,
        conversations: List<Session>,
        deletedKeys: Set<SessionKey> = emptySet(),
        defaultAssistant: String = "assistant",
        backgroundSupervisor: String? = null,
    ): Boolean {
        val activeScope = scope ?: return false
        val target = restoring ?: awaitingRow ?: return false
        val row = conversations.firstOrNull { it.key == target }
        return when (
            val outcome = PhoneChatResumptionRules.reconcile(
                current = current,
                restoring = restoring,
                awaitingRow = awaitingRow,
                mainSession = mainSession,
                row = row,
                confirmedDeletedOrMissing = target in deletedKeys,
                activeAssistant = activeScope.assistant,
                defaultAssistant = defaultAssistant,
                backgroundSupervisor = backgroundSupervisor,
            )
        ) {
            PhoneChatReconcile.Keep -> false
            is PhoneChatReconcile.Persist -> {
                awaitingRow = null
                record(outcome.choice, activeScope)
                false
            }
            PhoneChatReconcile.FallbackToMain -> {
                returnToMain(activeScope)
                true
            }
        }
    }

    /** Explicitly returns to Main Chat when a restored conversation is confirmed gone (404 / archived / deleted). */
    fun fallbackFrom(key: SessionKey): Boolean {
        val activeScope = scope ?: return false
        if (restoring != key) return false
        returnToMain(activeScope)
        return true
    }

    fun returnToMain(expectedScope: PhoneChatScope? = scope) {
        val activeScope = scope ?: return
        if (expectedScope != activeScope) return
        restoring = null
        awaitingRow = null
        record(PhoneChatChoice.Main, activeScope)
    }

    fun saveBar(order: List<String>, expectedScope: PhoneChatScope) {
        if (scope != expectedScope || order == bar) return
        store.writeBar(expectedScope, order)
        bar = order
    }

    fun runApplying(block: () -> Unit) {
        applying = true
        try {
            block()
        } finally {
            applying = false
        }
    }

    private fun record(next: PhoneChatChoice, targetScope: PhoneChatScope) {
        if (choice == next) return
        choice = next
        store.writeChoice(targetScope, next)
    }
}

/**
 * Ambient holder connecting `PersonaShell` and `AssistantScreen` when compact-phone **Chats first** is enabled.
 * Null outside the active compact-phone trial, guaranteeing zero behavioral change when off.
 */
data class PhoneChatsResumeHost(
    val scope: PhoneChatScope,
    val controller: PhoneChatResumeController,
)

val LocalPhoneChatsResumeHost = compositionLocalOf<PhoneChatsResumeHost?> { null }
