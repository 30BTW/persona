package persona.feature.chat

import android.content.Context
import androidx.core.content.edit
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer

internal const val DECISION_SHOWN_PREFS = "decision_cards_shown"
internal const val DECISION_SHOWN_CARD_LIMIT = 200
internal const val DECISION_SHOWN_SESSION_LIMIT = 200

private const val SESSIONS_KEY = "sessions"
private const val CARD_KEY_PREFIX = "cards:"

/**
 * Device-local memory of decision cards whose dock auto-opened in a conversation. Card IDs are kept oldest-first and
 * capped per conversation; the least recently shown conversations are evicted so the preferences stay bounded too.
 */
internal class DecisionCardShownStore(context: Context) : DecisionShownCache {
    private val prefs = context.applicationContext
        .getSharedPreferences(DECISION_SHOWN_PREFS, Context.MODE_PRIVATE)
    private val idsSerializer = ListSerializer(String.serializer())

    override fun unshown(session: SessionKey, ids: List<String>): List<String> {
        if (ids.isEmpty()) return emptyList()
        val shown = readList(CARD_KEY_PREFIX + session.path).toSet()
        return ids.filterNot { it in shown }
    }

    override fun markShown(session: SessionKey, ids: List<String>) {
        if (ids.isEmpty()) return
        val cardKey = CARD_KEY_PREFIX + session.path
        val merged = readList(cardKey).toMutableList()
        val known = merged.toMutableSet()
        ids.forEach { id -> if (known.add(id)) merged.add(id) }
        val kept = merged.takeLast(DECISION_SHOWN_CARD_LIMIT)

        val sessions = readList(SESSIONS_KEY).filterNot { it == session.path } + session.path
        val retainedSessions = sessions.takeLast(DECISION_SHOWN_SESSION_LIMIT)
        val retainedSessionSet = retainedSessions.toSet()
        val staleCardKeys = prefs.all.keys.filter { key ->
            key.startsWith(CARD_KEY_PREFIX) && key.removePrefix(CARD_KEY_PREFIX) !in retainedSessionSet
        }
        prefs.edit {
            putString(cardKey, encode(kept))
            putString(SESSIONS_KEY, encode(retainedSessions))
            staleCardKeys.forEach { remove(it) }
        }
    }

    private fun readList(key: String): List<String> {
        val raw = prefs.getString(key, null) ?: return emptyList()
        return runCatching { JsonCodec.decodeFromString(idsSerializer, raw) }.getOrDefault(emptyList())
    }

    private fun encode(ids: List<String>): String = JsonCodec.encodeToString(idsSerializer, ids)
}
