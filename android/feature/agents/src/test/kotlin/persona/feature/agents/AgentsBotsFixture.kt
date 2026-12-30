package persona.feature.agents

import java.time.Duration
import java.time.Instant
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.MutableStateFlow
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots

/** The paired hub's bots for a test: [bots] as the hub last sent them, and how many screens follow them. */
internal class FakeBots(list: List<AgentBot> = emptyList(), initialRestored: Boolean = true) : AgentBots {
    override val bots = MutableStateFlow(list)
    override val restored = MutableStateFlow(initialRestored)
    override val reopening = MutableStateFlow(emptySet<SessionKey>())
    val following = AtomicInteger()
    val reads = AtomicInteger()
    override suspend fun follow() {
        following.incrementAndGet()
        reads.incrementAndGet()
        try { awaitCancellation() } finally { following.decrementAndGet() }
    }
}

internal fun bot(
    name: String, status: AgentBotStatus = AgentBotStatus.Idle, agent: String? = "claude", machine: String = "laptop", needsYou: Int = 0,
    ask: String? = null, preview: String? = null, purpose: String? = null, activeAt: Instant? = null, session: String? = "chat-$name", label: String? = null,
) = AgentBot(id = "bot_orca-${name.hashCode().toUInt().toString(16)}:endpoint", name = name, machineId = machine, sessionId = session, agent = agent,
    agentLabel = label, purpose = purpose, status = status, needsYou = needsYou, ask = ask, preview = preview, activeAtMs = activeAt?.toEpochMilli() ?: 0)

/** A bot in every state, one with a long name, two with names in other scripts, one whose agent the app has no mark for. */
internal fun botsInEveryState(now: Instant): List<AgentBot> {
    fun ago(minutes: Long) = now.minus(Duration.ofMinutes(minutes))
    return listOf(
        bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2, ask = "Two sources disagree. Which one should the summary follow?", activeAt = ago(1)),
        bot("mybot", AgentBotStatus.Working, agent = "codex", preview = "Reading the logs", activeAt = ago(0)),
        bot("晨报机器人", agent = "grok", preview = "今天的晨报已经写好，共 6 条", activeAt = ago(42)), // i18n-ignore: a bot's own name and words
        bot("Release notes and changelog helper for every repository", agent = "opencode", purpose = "Drafts the release notes from merged work", activeAt = ago(180)),
        bot("レビュー当番", AgentBotStatus.Paused, agent = "nova", label = "Nova", preview = "Paused by you", activeAt = ago(60 * 26)), // i18n-ignore: a bot's own name
        bot("Garden", AgentBotStatus.Unavailable, agent = "agy", machine = "box", activeAt = ago(60 * 24 * 6)),
    )
}
