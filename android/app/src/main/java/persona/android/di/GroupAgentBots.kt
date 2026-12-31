package persona.android.di

import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import persona.core.contracts.OrcaOnly
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotChat
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotTarget

/**
 * One hub's bots with their computers in the merged lists' ids, so a tap reaches the right hub's chat. The bot's own id
 * stays: its color goes by it, the same as on the hub's other clients.
 */
internal fun AgentBots.inGroup(names: GroupNames): AgentBots {
    if (names.plain) return this
    val source = this
    return object : AgentBots {
        override val bots = source.bots.map { list -> list.map { it.copy(machineId = names.machineId(it.machineId)) } }
        override val restored = source.restored
        override val reopening = source.reopening.map { chats -> chats.mapTo(HashSet(), names::key) }
        override val orcaOnly = source.orcaOnly.map { held ->
            OrcaOnly(held.bots.mapTo(HashSet()) { it.copy(machineId = names.machineId(it.machineId)) }, held.chats.mapTo(HashSet(), names::key))
        }
        override suspend fun follow() = source.follow()
    }
}

/** The hub's side takes its own computers' ids; what it opens is a chat of the merged lists. */
internal fun BotChats.inGroup(names: GroupNames): BotChats {
    if (names.plain) return this
    val source = this
    fun raw(target: BotTarget) = target.copy(machineId = names.rawMachine(target.machineId))
    return object : BotChats {
        override suspend fun list(target: BotTarget) = source.list(raw(target)).copy(target = target)
        override suspend fun open(target: BotTarget, chat: BotChat) = names.key(source.open(raw(target), chat))
        override suspend fun create(target: BotTarget) = names.key(source.create(raw(target)))
        override suspend fun earlier(target: BotTarget) = source.earlier(raw(target))
        override suspend fun accepted(target: BotTarget) = source.accepted(raw(target))
    }
}

/** Every paired hub's bots, hub after hub, each in its hub's order. One that cannot be reached keeps what this phone has of it. */
internal fun mergedAgentBots(hubs: List<AgentBots>): AgentBots? = if (hubs.size < 2) hubs.singleOrNull() else object : AgentBots {
    override val bots: Flow<List<AgentBot>> = combine(hubs.map { it.bots }) { lists -> lists.asList().flatten() }
    override val restored: Flow<Boolean> = combine(hubs.map { it.restored }) { flags -> flags.all { it } }
    override val reopening: Flow<Set<SessionKey>> = combine(hubs.map { it.reopening }) { sets -> sets.flatMapTo(HashSet()) { it } }
    override val orcaOnly: Flow<OrcaOnly> = combine(hubs.map { it.orcaOnly }) { all ->
        OrcaOnly(all.flatMapTo(HashSet()) { it.bots }, all.flatMapTo(HashSet()) { it.chats })
    }
    override suspend fun follow(): Unit = coroutineScope { hubs.forEach { launch { it.follow() } } }
}
