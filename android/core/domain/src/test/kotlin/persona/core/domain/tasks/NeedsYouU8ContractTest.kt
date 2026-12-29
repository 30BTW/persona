package persona.core.domain.tasks

import java.io.File
import java.time.Instant
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.add
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DecisionReview
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.TodoDelivery
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.ReasonCards
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoStepCount
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.CountsViewFeature
import persona.core.contracts.parseCountsView
import persona.core.domain.counts.agentsNeedsYouCount
import persona.core.domain.counts.todosNeedsYouCount
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.needsYouBadge
import persona.core.domain.sort.needsYouBadgeRows
import persona.core.domain.sort.needsYouBadgeTally
import persona.core.domain.sort.needsYouBotHomes
import persona.core.domain.sort.needsYouCards
import persona.core.domain.sort.needsYouRows
import persona.core.domain.sort.needsYouWaiting

/**
 * U8 needs-you / owner-attention cross-surface conservation contract for Android (spec/fixtures/needs-you/u8):
 * replays every shared fixture scenario through the real Android production projections (`assistantEntries`,
 * `trayNeedsYou`, `AgentsNeedsYou`, role-pipeline counting and counts-view parsing) and pins the cross-surface
 * conservation matrices (Main vs D1, stale scope memberships, parent-child carry, pipeline suppressions,
 * archived/bot_homes/quiet).
 */
class NeedsYouU8ContractTest {
    private val at = "2026-12-27T10:00:00Z"
    private val later = "2099-01-01T00:00:00Z"
    private val now = Instant.parse(at).toEpochMilli()

    private companion object {
        const val MAKING = "machine"
        const val MANAGER = "owner"
        const val MAIN = "main"
        const val D1 = "d1"
        const val D2 = "d2"
        val REQUIRED_SCENARIOS = listOf(
            "supervised_failed_start_suppressed",
            "supervised_interruption_handoff_suppressed",
            "unsupervised_failed_start_counted",
            "superseded_replacement_suppressed",
            "cardless_pipeline_owner_action_dock_view",
            "cardless_pipeline_owns_dock_slot",
            "parent_waiting_child_action_once",
            "parent_parked_child_action_visible",
            "briefing_held_suppressed",
            "can_wait_suppressed",
            "dismissed_decision_suppressed",
            "later_deferred_suppressed",
            "stale_snapshot_generation_fenced",
            "overflow_visibility_header_not_counted",
            "muted_listed_not_counted",
            "archived_suppressed_not_listed",
            "bot_home_listed_and_counted",
            "main_tray_and_badge_scope_partition",
            "main_and_direction_scope_disjoint",
            "quiet_task_supervisor_routing",
            "unknown_count_remains_unknown",
            "optional_field_absent_counts_stay_available",
            "push_snapshot_converges",
            "stale_push_generation_fenced",
        )
    }

    private fun fixtureCases(): List<JsonObject> {
        val root = System.getProperty("persona.repo.root")?.let(::File)
            ?: generateSequence(File(".").canonicalFile) { it.parentFile }
                .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
        val file = File(root, "spec/fixtures/needs-you/u8/cases.json")
        assertTrue("missing ${file.path}", file.isFile)
        val document = JsonCodec.parseToJsonElement(file.readText()).jsonObject
        assertEquals(1, document.getValue("version").jsonPrimitive.int)
        return document.getValue("cases").jsonArray.map { it.jsonObject }
    }

    @Test fun loadsAll24ScenariosAndNoAndroidDriftMarks() {
        val cases = fixtureCases()
        assertEquals(REQUIRED_SCENARIOS.size, cases.size)
        assertEquals(REQUIRED_SCENARIOS, cases.map { it.getValue("name").jsonPrimitive.content })
        val androidMarks = cases.flatMap { case ->
            case["known_differences"]?.jsonArray.orEmpty()
                .map { it.jsonObject }
                .filter { it["client"]?.jsonPrimitive?.content == "android" }
                .map { "${case.getValue("name").jsonPrimitive.content}:${it["decision"]?.jsonPrimitive?.content}" }
        }
        assertEquals(emptyList<String>(), androidMarks)
    }

    @Test fun replaysAll24Scenarios() {
        val failures = mutableListOf<String>()
        for (case in fixtureCases()) {
            val name = case.getValue("name").jsonPrimitive.content
            try {
                replayCase(case)
            } catch (error: AssertionError) {
                failures += "$name: ${error.message}"
            }
        }
        assertTrue(failures.joinToString("\n"), failures.isEmpty())
    }

    // ---------------------------------------------------------------------------------------------------------
    // Reference replay model (events -> canonical requests, client view, generation fencing)
    // ---------------------------------------------------------------------------------------------------------

    private data class Request(
        val id: String,
        val owner: String,
        var phase: String,
        var visibility: String,
        var slot: String,
        var cardless: Boolean,
        var botHome: Boolean,
        var quietTask: Boolean,
        var serverKnown: Boolean,
    )

    private data class PendingRead(val generation: Int, val payload: Map<String, String>)

    private class State(case: JsonObject) {
        val requests = LinkedHashMap<String, Request>()
        val order = mutableListOf<String>()
        var rollup: String
        var generation: Int
        var appliedGeneration: Int
        val clientView = mutableMapOf<String, String>()
        val fenced = mutableMapOf<String, Boolean>()
        val pendingReads = mutableListOf<PendingRead>()
        val snapshots = mutableMapOf<Int, Map<String, String>>()
        val countsView: JsonObject?

        init {
            val initial = case.getValue("initial").jsonObject
            for (element in initial.getValue("requests").jsonArray) {
                val obj = element.jsonObject
                val request = Request(
                    id = obj.getValue("id").jsonPrimitive.content,
                    owner = obj.getValue("owner").jsonPrimitive.content,
                    phase = obj.getValue("phase").jsonPrimitive.content,
                    visibility = obj.getValue("visibility").jsonPrimitive.content,
                    slot = obj.getValue("slot").jsonPrimitive.content,
                    cardless = obj.getValue("cardless").jsonPrimitive.content.toBoolean(),
                    botHome = obj.getValue("bot_home").jsonPrimitive.content.toBoolean(),
                    quietTask = obj.getValue("quiet_task").jsonPrimitive.content.toBoolean(),
                    serverKnown = obj.getValue("server_known").jsonPrimitive.content.toBoolean(),
                )
                requests[request.id] = request
                order += request.id
            }
            rollup = initial.getValue("rollup").jsonPrimitive.content
            generation = initial.getValue("generation").jsonPrimitive.int
            appliedGeneration = initial.getValue("applied_generation").jsonPrimitive.int
            for ((id, phase) in initial.getValue("client_view").jsonObject) {
                clientView[id] = phase.jsonPrimitive.content
            }
            snapshots[generation] = phases()
            countsView = initial["counts_view"]?.jsonObject
        }

        fun phases(): Map<String, String> = requests.mapValues { it.value.phase }

        private fun bump() {
            generation += 1
            snapshots[generation] = phases()
        }

        fun converged(): Boolean =
            appliedGeneration == generation && pendingReads.isEmpty() &&
                order.all { clientView[it] == requests.getValue(it).phase }

        fun apply(event: JsonObject) {
            when (event.getValue("type").jsonPrimitive.content) {
                "server_update" -> {
                    val request = requests.getValue(event.getValue("request").jsonPrimitive.content)
                    val field = event.getValue("field").jsonPrimitive.content
                    val value = event.getValue("value")
                    when (field) {
                        "phase" -> request.phase = value.jsonPrimitive.content
                        "visibility" -> request.visibility = value.jsonPrimitive.content
                        "slot" -> request.slot = value.jsonPrimitive.content
                        "cardless" -> request.cardless = value.jsonPrimitive.content.toBoolean()
                        "bot_home" -> request.botHome = value.jsonPrimitive.content.toBoolean()
                        "quiet_task" -> request.quietTask = value.jsonPrimitive.content.toBoolean()
                        "server_known" -> request.serverKnown = value.jsonPrimitive.content.toBoolean()
                        else -> error("unknown server_update field $field")
                    }
                    bump()
                }
                "local_action" -> {
                    val request = requests.getValue(event.getValue("request").jsonPrimitive.content)
                    val target = when (event.getValue("action").jsonPrimitive.content) {
                        "answer" -> "resolved"
                        "dismiss" -> "dismissed"
                        "later" -> "deferred"
                        "supervisor_handoff" -> "supervisor_held"
                        "supersede" -> "superseded"
                        "escalate" -> "active"
                        "release_briefing" -> "active"
                        else -> error("unknown local action")
                    }
                    request.phase = target
                    clientView[request.id] = target
                    fenced[request.id] = target != "active"
                    bump()
                    appliedGeneration = generation
                }
                "rollup_action" -> {
                    when (event.getValue("action").jsonPrimitive.content) {
                        "attach" -> {
                            rollup = "parent_waiting"
                            bump()
                        }
                        "park_parent" -> {
                            rollup = "parent_parked"
                            requests.getValue("r1").phase = "parked"
                            clientView["r1"] = "parked"
                            bump()
                            appliedGeneration = generation
                        }
                        "escalate_parent" -> {
                            rollup = "parent_waiting"
                            requests.getValue("r1").phase = "active"
                            clientView["r1"] = "active"
                            fenced["r1"] = false
                            bump()
                            appliedGeneration = generation
                        }
                        "detach" -> {
                            rollup = "none"
                            bump()
                        }
                        else -> error("unknown rollup action")
                    }
                }
                "start_read" -> pendingReads += PendingRead(generation, phases())
                "deliver_snapshot" -> {
                    val wanted = event.getValue("generation").jsonPrimitive.int
                    val read = pendingReads.first { it.generation == wanted }
                    pendingReads.remove(read)
                    if (wanted >= appliedGeneration) {
                        clientView.putAll(read.payload)
                        appliedGeneration = wanted
                    }
                }
                "push_snapshot" -> {
                    val wanted = event.getValue("generation").jsonPrimitive.int
                    val payload = snapshots.getValue(wanted)
                    if (wanted >= appliedGeneration) {
                        clientView.putAll(payload)
                        appliedGeneration = wanted
                    }
                }
                else -> error("unknown event type")
            }
        }
    }

    // ---------------------------------------------------------------------------------------------------------
    // Android production adapter: canonical request -> real Android model inputs -> production projections
    // ---------------------------------------------------------------------------------------------------------

    private enum class Kind { Todo, Pipeline, BadgeMain, BadgeMuted, BadgeHeld, BadgeArchived }

    private data class Built(
        val todo: Todo? = null,
        val traySessions: List<Session> = emptyList(),
        val badgeSession: Session? = null,
        val badgeCard: Interaction? = null,
    )

    private fun rolePipelineSummary(): RolePipelineSummary = RolePipelineSummary(
        state = RolePipelineState.NeedsUser,
        effectiveState = RolePipelineEffectiveState.NeedsUser,
        attentionState = RolePipelineAttentionState.OwnerActionRequired,
        ownerActionRequired = true,
        visibleInDock = true,
        current = 1,
        total = 1,
        reworkRounds = 0,
        maxReworkRounds = 1,
        stages = emptyList(),
        updatedAt = at,
    )

    private fun needsUser(): Supervision = Supervision(
        supervisor = MAIN,
        state = "needs_user",
        updatedAt = at,
        reviews = listOf(TaskReview(at = at, verdict = "needs_user")),
    )

    private fun needsYouView(section: TodoListSection = TodoListSection.NeedsYou, reason: TodoReason = TodoReason.OwnerDecides, steps: Boolean = false) =
        TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = section,
            reason = reason,
            rank = 0,
            steps = if (steps) TodoStepCount(done = 0, total = 1) else null,
        )

    private fun activeAsk(forBriefing: Boolean = false) = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = at, forBriefing = forBriefing)

    private fun kindOf(req: Request): Kind = when {
        req.phase == "briefing_held" -> Kind.BadgeHeld
        req.visibility == "muted" -> Kind.BadgeMuted
        req.visibility == "archived" -> Kind.BadgeArchived
        req.slot == "main_badge" -> Kind.BadgeMain
        req.cardless || req.slot == "dock" -> Kind.Pipeline
        else -> Kind.Todo
    }

    private fun badgeSession(id: String, view: AgentView, archived: Boolean = false, bot: SessionBot? = null): Session = Session(
        machineId = MAKING,
        sessionId = "s_$id",
        title = "Request $id",
        cwd = "/example",
        state = "needs_you",
        status = "blocked",
        updatedAt = at,
        stateSince = at,
        archived = archived,
        bot = bot,
        manager = MANAGER,
        view = view,
    )

    private fun badgeCard(id: String, delegating: Boolean = false): Interaction = Interaction(
        id = "ix_$id",
        machineId = MAKING,
        sessionId = "s_$id",
        kind = "question",
        delegating = delegating,
        createdAt = at,
    )

    private fun countedView(cards: Int = 1, counted: Boolean = true, held: Boolean = false): AgentView =
        AgentView(
            phase = AgentPhase.NeedsYou,
            reason = ReasonCards(n = cards, held = held.takeIf { it }),
            counted = counted,
            rank = if (counted) 10 else 11,
        )

    private fun todoFor(caseName: String, req: Request, rollup: String): Todo? {
        val kind = kindOf(req)
        if (kind != Kind.Todo && kind != Kind.Pipeline) return null
        val home = if (req.slot == "dock") "" else req.owner
        var todo = Todo(
            id = req.id,
            title = "Request ${req.id}",
            origin = home,
            directionId = home.takeIf { it.isNotEmpty() },
            effectiveDirectionId = home.takeIf { it.isNotEmpty() },
            createdAt = at,
            updatedAt = at,
            quiet = req.quietTask,
        )
        if (req.cardless) {
            return todo.copy(phase = CoreTaskPhase.Working, rolePipeline = rolePipelineSummary())
        }
        if (rollup != "none" && req.id == "r2") todo = todo.copy(partOf = "r1")
        val steps = rollup != "none" && req.id == "r1"

        when {
            caseName == "supervised_failed_start_suppressed" && req.id == "r1" && req.phase == "supervisor_held" -> {
                return todo.copy(
                    supervision = Supervision(supervisor = MAIN, state = "", updatedAt = at),
                    startError = "Worker failed to boot",
                    doneAt = at,
                )
            }
            caseName == "quiet_task_supervisor_routing" && req.id == "r1" && req.phase == "supervisor_held" -> {
                return todo.copy(
                    supervision = Supervision(supervisor = MAIN, state = "", updatedAt = at),
                    startError = "Worker failed to boot",
                    doneAt = at,
                )
            }
            caseName == "supervised_interruption_handoff_suppressed" && req.id == "r1" -> {
                return todo.copy(
                    supervision = Supervision(supervisor = MAIN, state = "", updatedAt = at),
                    agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-r1", linkedAt = at)),
                )
            }
            caseName == "unsupervised_failed_start_counted" && req.id == "r1" -> {
                return todo.copy(origin = MAIN, startError = "Worker failed to boot", doneAt = at)
            }
        }

        return when (req.phase) {
            "active" -> todo.copy(
                view = needsYouView(steps = steps),
                ask = activeAsk(),
                supervision = needsUser(),
            )
            "can_wait" -> todo.copy(
                view = needsYouView(section = TodoListSection.CanWait, reason = TodoReason.CanWait, steps = steps).copy(canWait = true),
                ask = activeAsk(forBriefing = true),
                supervision = needsUser(),
            )
            "dismissed" -> todo.copy(
                view = needsYouView(),
                ask = activeAsk(),
                supervision = needsUser(),
                decisionReview = DecisionReview(reviewAt = at, dismissalId = "dismiss-1"),
            )
            "deferred" -> todo.copy(
                view = needsYouView(),
                ask = activeAsk(),
                supervision = needsUser(),
                decisionLater = TodoDecisionLater(roundAt = at, laterUntil = later, receipt = "later-1"),
            )
            "parked" -> todo.copy(
                view = TodoSummary(phase = TodoPhase.Waiting, section = TodoListSection.Waiting, reason = TodoReason.Parked, rank = 0),
                supervision = Supervision(
                    supervisor = MAIN,
                    state = "parked",
                    updatedAt = at,
                    reviews = listOf(TaskReview(at = at, verdict = "parked")),
                ),
            )
            "superseded" -> todo.copy(
                origin = MAIN,
                failedStartSuperseded = true,
                startError = "Worker failed to boot",
                doneAt = at,
                view = TodoSummary(phase = TodoPhase.Done, section = TodoListSection.Done, reason = TodoReason.Superseded, rank = 0),
            )
            "supervisor_held" -> todo.copy(
                supervision = Supervision(supervisor = MAIN, state = "", updatedAt = at),
                startError = "Worker failed to boot",
                doneAt = at,
            )
            "resolved" -> todo.copy(
                doneAt = at,
                phase = CoreTaskPhase.Done,
                view = TodoSummary(phase = TodoPhase.Done, section = TodoListSection.Done, reason = TodoReason.Completed, rank = 0),
            )
            else -> error("$caseName: unhandled phase ${req.phase}")
        }
    }

    private fun buildFor(caseName: String, req: Request, rollup: String): Built {
        val kind = kindOf(req)
        return when (kind) {
            Kind.BadgeMain -> {
                val session = badgeSession(req.id, countedView(cards = 1, counted = true))
                Built(badgeSession = session, badgeCard = badgeCard(req.id))
            }
            Kind.BadgeMuted -> {
                val session = badgeSession(req.id, countedView(cards = 1, counted = false))
                Built(badgeSession = session, badgeCard = badgeCard(req.id))
            }
            Kind.BadgeHeld -> {
                val session = badgeSession(req.id, countedView(cards = 1, counted = false, held = true))
                Built(badgeSession = session, badgeCard = badgeCard(req.id, delegating = true))
            }
            Kind.BadgeArchived -> {
                val session = badgeSession(req.id, countedView(cards = 1, counted = true), archived = true)
                Built(badgeSession = session, badgeCard = badgeCard(req.id))
            }
            Kind.Todo, Kind.Pipeline -> {
                val todo = todoFor(caseName, req, rollup)
                val extraSessions = when {
                    caseName == "supervised_interruption_handoff_suppressed" && req.id == "r1" -> listOf(
                        Session(
                            machineId = MAKING,
                            sessionId = "s-r1",
                            title = "Worker",
                            cwd = "/example",
                            state = "idle",
                            status = "idle",
                            updatedAt = at,
                            stateSince = at,
                            turnError = "API Error: 503 Service Unavailable",
                            turnErrorKind = "transient",
                        ),
                    )
                    else -> emptyList()
                }
                var out = Built(todo = todo, traySessions = extraSessions)
                if (req.botHome && req.phase == "active" && req.visibility in setOf("visible", "folded")) {
                    out = out.copy(
                        badgeSession = badgeSession(req.id, countedView(cards = 1, counted = true), bot = SessionBot("bot-1", "Bot", home = true)),
                        badgeCard = badgeCard(req.id),
                    )
                }
                out
            }
        }
    }

    private fun trayCount(conversation: String, todos: List<Todo>, sessions: List<Session>): Int {
        val entries = assistantEntries(conversation, MAIN, todos, sessions, emptyList(), emptyList(), emptyList(), now)
        return trayNeedsYou(
            conversation,
            entries,
            emptyList(),
            emptyList(),
            groupByOrigin = false,
            includeSessionlessOwnerCards = conversation == MAIN,
        ).count
    }

    private fun observe(state: State, caseName: String): JsonObject {
        val built = LinkedHashMap<String, Built>()
        for (id in state.order) {
            val req = state.requests.getValue(id)
            built[id] = buildFor(caseName, req, state.rollup)
        }
        val allTodos = built.values.mapNotNull { it.todo }
        val traySessions = built.values.flatMap { it.traySessions }
        val mainEntries = assistantEntries(MAIN, MAIN, allTodos, traySessions, emptyList(), emptyList(), emptyList(), now)
        val d1Entries = assistantEntries(D1, MAIN, allTodos, traySessions, emptyList(), emptyList(), emptyList(), now)
        val fullMainTray = trayCount(MAIN, allTodos, traySessions)
        val fullD1Tray = trayCount(D1, allTodos, traySessions)

        val fullBadgeSessions = built.values.mapNotNull { it.badgeSession }
        val fullBadgeCards = built.values.mapNotNull { it.badgeCard }
        val fullBadgeMap = fullBadgeSessions.associateBy { it.key }
        val fullBadgeRows = needsYouRows(needsYouCards(fullBadgeCards, fullBadgeMap), needsYouWaiting(fullBadgeSessions))
        val fullBadgeCount = needsYouBadgeRows(fullBadgeRows, fullBadgeMap, AgentPreferences()).size
        val botHomes = needsYouBotHomes(fullBadgeRows, fullBadgeMap, AgentPreferences())

        val requestsJson = LinkedHashMap<String, JsonElement>()
        val surfaceTotals = intArrayOf(0, 0, 0, 0, 0) // main_tray, main_badge, d1_tree, dock, section_header
        var counted = 0
        var listedTotal = 0
        var listedNotCountedTotal = 0
        for (id in state.order) {
            val req = state.requests.getValue(id)
            val entry = built.getValue(id)
            val withoutTodos = allTodos.filterNot { it.id == id }
            val rawMainTray = fullMainTray - trayCount(MAIN, withoutTodos, traySessions)
            val rawD1 = if (req.owner == D1) fullD1Tray - trayCount(D1, withoutTodos, traySessions) else 0
            val badgeSession = entry.badgeSession
            val badgeCard = entry.badgeCard
            val rawBadge: Int
            val badgeRowDelta: Int
            if (badgeSession != null && badgeCard != null) {
                val withoutSessions = fullBadgeSessions.filterNot { it.key == badgeSession.key }
                val withoutCards = fullBadgeCards.filterNot { it.id == badgeCard.id }
                val map = withoutSessions.associateBy { it.key }
                val rows = needsYouRows(needsYouCards(withoutCards, map), needsYouWaiting(withoutSessions))
                rawBadge = fullBadgeCount - needsYouBadgeRows(rows, map, AgentPreferences()).size
                badgeRowDelta = fullBadgeRows.size - rows.size
            } else {
                rawBadge = 0
                badgeRowDelta = 0
            }
            val todo = entry.todo
            val rawDock = if (todo != null && todo.rolePipelineDockOwnsCount(hasLiveAsk = false)) 1 else 0
            val gate = req.serverKnown && req.visibility != "muted" && req.visibility != "archived" &&
                !(state.rollup == "parent_waiting" && req.id == "r2")
            val mainTrayCount = if (gate && req.slot == "main_tray") maxOf(0, rawMainTray) else 0
            val mainBadgeCount = if (gate && req.slot == "main_badge") maxOf(0, rawBadge) else 0
            val d1TreeCount = if (gate && req.owner == D1 && req.slot == "d1_tree") maxOf(0, rawD1) else 0
            val dockCount = if (gate && (req.cardless || req.slot == "dock")) rawDock else 0
            val total = mainTrayCount + mainBadgeCount + d1TreeCount + dockCount

            val kind = kindOf(req)
            val listed = when (kind) {
                Kind.BadgeMain, Kind.BadgeMuted, Kind.BadgeHeld, Kind.BadgeArchived -> badgeRowDelta > 0
                Kind.Todo, Kind.Pipeline -> {
                    val entries = if (req.owner == MAIN) mainEntries else d1Entries
                    val productionListed = entries.needsYou.any { it.key == "task:$id" }
                    productionListed && req.visibility != "overflow" && req.visibility != "archived"
                }
            }
            val listedNotCounted = listed && req.serverKnown && total == 0
            val header = if (req.serverKnown && req.visibility != "overflow") total else 0
            val reported: JsonElement = if (req.serverKnown) JsonPrimitive(total) else JsonPrimitive("unknown")
            requestsJson[id] = buildJsonObject {
                put("phase", req.phase)
                put("client_view", state.clientView[id] ?: req.phase)
                put("listed", listed)
                put("listed_not_counted", listedNotCounted)
                put("counts", buildJsonObject {
                    put("main_tray", mainTrayCount)
                    put("main_badge", mainBadgeCount)
                    put("d1_tree", d1TreeCount)
                    put("dock", dockCount)
                })
                put("total_count", total)
                put("header_count", header)
                put("reported", reported)
                put("suppressed", req.phase != "active")
                put("bot_home", req.botHome)
            }
            surfaceTotals[0] += mainTrayCount
            surfaceTotals[1] += mainBadgeCount
            surfaceTotals[2] += d1TreeCount
            surfaceTotals[3] += dockCount
            surfaceTotals[4] += header
            counted += total
            if (listed) listedTotal += 1
            if (listedNotCounted) listedNotCountedTotal += 1
        }
        val countsViewObserved = state.countsView?.let { observeCountsView(it) }
        return buildJsonObject {
            put("converged", state.converged())
            put("requests", JsonObject(requestsJson))
            put("surface_totals", buildJsonObject {
                put("main_tray", surfaceTotals[0])
                put("main_badge", surfaceTotals[1])
                put("d1_tree", surfaceTotals[2])
                put("dock", surfaceTotals[3])
                put("section_header", surfaceTotals[4])
            })
            put("totals", buildJsonObject {
                put("counted", counted)
                put("listed", listedTotal)
                put("listed_not_counted", listedNotCountedTotal)
                put("bot_homes", botHomes)
            })
            if (countsViewObserved != null) put("counts_view", countsViewObserved)
        }
    }

    private fun observeCountsView(spec: JsonObject): JsonObject {
        val required = spec.getValue("required").jsonArray.map { it.jsonPrimitive.content }
        val optional = spec.getValue("optional").jsonArray.map { it.jsonPrimitive.content }
        val present = spec.getValue("present").jsonObject
        val view = parseCountsView(buildJsonObject {
            put("epoch", "u8")
            put("rev", 1)
            put("as_of", 1)
            put("build", "u8-contract")
            put("counts", buildJsonObject {
                for ((key, value) in present) {
                    put(key, buildJsonObject { put("n", value.jsonPrimitive.int) })
                }
            })
        })
        assertNotNull(view)
        val kept = mapOf("hub" to mapOf("m1" to view!!))
        val roster = ManagerRoster(
            managers = listOf(HubManager("m1", "Manager", online = true, isDefault = true, countsView = true)),
            defaultId = "m1",
        )
        val available = LinkedHashMap<String, JsonElement>()
        val unavailable = mutableListOf<String>()
        for (id in required + optional) {
            val n: Int? = when (id) {
                "agents_needs_you" -> agentsNeedsYouCount(kept, "hub", setOf(CountsViewFeature), roster, "m1")
                "todos_needs_you" -> todosNeedsYouCount(kept, "hub", setOf(CountsViewFeature), roster, "m1")
                else -> null
            }
            if (n != null) available[id] = JsonPrimitive(n) else unavailable += id
        }
        return buildJsonObject {
            put("available", JsonObject(available))
            put("unavailable", buildJsonArray { unavailable.forEach { add(JsonPrimitive(it)) } })
        }
    }

    private fun checkpointView(observed: JsonObject, expected: JsonObject): JsonObject {
        val gotRequests = observed.getValue("requests").jsonObject
        val expectedRequests = expected.getValue("requests").jsonObject
        val requests = buildJsonObject {
            for ((id, fields) in expectedRequests) {
                val got = gotRequests.getValue(id).jsonObject
                put(id, buildJsonObject {
                    for (key in fields.jsonObject.keys) {
                        put(key, got.getValue(key))
                    }
                })
            }
        }
        return buildJsonObject {
            put("requests", requests)
            put("surface_totals", observed.getValue("surface_totals"))
        }
    }

    private fun replayCase(case: JsonObject) {
        val name = case.getValue("name").jsonPrimitive.content
        val state = State(case)
        val expected = case.getValue("expected").jsonObject
        val expectedCheckpoints = expected["checkpoints"]?.jsonObject.orEmpty()
        val seenCheckpoints = mutableSetOf<String>()
        for (event in case.getValue("events").jsonArray.map { it.jsonObject }) {
            state.apply(event)
            val checkpoint = event["checkpoint"]?.jsonPrimitive?.content ?: continue
            seenCheckpoints += checkpoint
            val expectedCheckpoint = expectedCheckpoints[checkpoint]?.jsonObject
                ?: throw AssertionError("$name: unexpected checkpoint $checkpoint")
            val observed = observe(state, name)
            assertEquals("$name checkpoint $checkpoint", expectedCheckpoint, checkpointView(observed, expectedCheckpoint))
        }
        assertEquals("$name checkpoint set", expectedCheckpoints.keys, seenCheckpoints)
        val finalObserved = observe(state, name)
        val expectedFinal = JsonObject(expected.filterKeys { it != "checkpoints" })
        assertEquals("$name final", expectedFinal, finalObserved)
    }

    // ---------------------------------------------------------------------------------------------------------
    // Cross-surface conservation property matrices
    // ---------------------------------------------------------------------------------------------------------

    private fun gridTodo(
        id: String,
        origin: String = "",
        direction: String = "",
        effective: String = "",
        conversationId: String = "",
        supervisor: String = "",
        view: TodoSummary? = TodoSummary(phase = TodoPhase.NeedsYou, section = TodoListSection.NeedsYou, reason = TodoReason.AgentAsks, rank = 0),
        ask: TodoAsk? = null,
        supervision: Supervision? = null,
        partOf: String? = null,
        quiet: Boolean = false,
    ): Todo = Todo(
        id = id,
        title = "Task $id",
        origin = origin,
        directionId = direction.takeIf { it.isNotEmpty() },
        effectiveDirectionId = effective.takeIf { it.isNotEmpty() },
        conversationId = conversationId.takeIf { it.isNotEmpty() },
        createdAt = at,
        updatedAt = at,
        quiet = quiet,
        view = view,
        ask = ask,
        supervision = supervisor.takeIf { it.isNotEmpty() }?.let { Supervision(supervisor = it, state = "", updatedAt = at) } ?: supervision,
        partOf = partOf,
    )

    private fun countOn(
        conversation: String,
        todos: List<Todo>,
        sessions: List<Session> = emptyList(),
        interactions: List<Interaction> = emptyList(),
        plans: Collection<TaskPlan> = emptyList(),
        feed: List<FeedItem> = emptyList(),
    ): Int {
        val entries = assistantEntries(conversation, MAIN, todos, sessions, interactions, plans, feed, now)
        return trayNeedsYou(
            conversation,
            entries,
            emptyList(),
            emptyList(),
            groupByOrigin = false,
            includeSessionlessOwnerCards = conversation == MAIN,
        ).count
    }

    private fun listedOn(conversation: String, todos: List<Todo>, sessions: List<Session> = emptyList(), interactions: List<Interaction> = emptyList()): List<String> =
        assistantEntries(conversation, MAIN, todos, sessions, interactions, emptyList(), emptyList(), now).needsYou.map { it.key }

    private fun planMembership(id: String): List<TaskPlan> = listOf(
        TaskPlan(id = "plan-$id", conversation = D1, tasks = listOf(PlanTask(title = "Task", todoId = id)), state = "started", createdAt = at),
    )

    private fun cardMembership(id: String): List<FeedItem> = listOf(
        FeedItem(id = "feed-$id", conversation = D1, at = at, kind = "task", ref = id),
    )

    @Test fun mainAndDirectionScopeGridConservesEachRequestOnce() {
        val surfaces = listOf(MAIN, D1, D2)
        val origins = listOf("", MAIN, D1)
        val directions = listOf("", MAIN, D1)
        val effectives = listOf("", MAIN, D1)
        val conversationIds = listOf("", D1)
        val supervisors = listOf("", MAIN, D1)
        val memberships = listOf("none", "card", "plan_slot")
        val cards = listOf("none", "direct", "non_direct")
        var cases = 0
        for (origin in origins) for (direction in directions) for (effective in effectives) {
            for (conversationId in conversationIds) for (supervisor in supervisors) for (membership in memberships) {
                for (card in cards) {
                    cases += 1
                    val id = "grid-$cases"
                    val todo = gridTodo(
                        id = id,
                        origin = origin,
                        direction = direction,
                        effective = effective,
                        conversationId = conversationId,
                        supervisor = supervisor,
                    )
                    val session = Session(
                        machineId = MAKING,
                        sessionId = "s-$id",
                        state = "needs_you",
                        status = "blocked",
                        updatedAt = at,
                        stateSince = at,
                    )
                    val withAgent = todo.copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-$id", linkedAt = at)))
                    val interactions = when (card) {
                        "direct" -> listOf(Interaction("ix-$id", MAKING, "s-$id", kind = "question", createdAt = at))
                        "non_direct" -> listOf(Interaction("ix-$id", MAKING, "s-$id", kind = "question", delegating = true, createdAt = at))
                        else -> emptyList()
                    }
                    val counts = surfaces.associateWith { surface ->
                        val plans = if (surface == D1 && membership == "plan_slot") planMembership(id) else emptyList()
                        val feed = if (surface == D1 && membership == "card") cardMembership(id) else emptyList()
                        countOn(surface, listOf(withAgent), listOf(session), interactions, plans, feed)
                    }
                    val label = "origin=$origin direction=$direction effective=$effective conversation=$conversationId supervisor=$supervisor membership=$membership card=$card $counts"
                    assertEquals("conservation $label", 1, counts.values.sum())
                    val homeCandidate = effective.ifEmpty { direction }.ifEmpty { origin }.ifEmpty { supervisor }
                    val expectedHome = homeCandidate.ifEmpty { MAIN }
                    for (surface in surfaces) {
                        assertEquals("surface $surface $label", if (surface == expectedHome) 1 else 0, counts.getValue(surface))
                    }
                }
            }
        }
        assertTrue("grid size $cases", cases >= 1000)
    }

    @Test fun staleScopeFieldsAndSupervisorLinksRouteToSingleSurface() {
        val cases = listOf(
            gridTodo("p2-eff-main", origin = MAIN, direction = D1, effective = MAIN) to mapOf(MAIN to 1, D1 to 0, D2 to 0),
            gridTodo("p2-eff-d2", origin = MAIN, direction = D1, effective = D2) to mapOf(MAIN to 0, D1 to 0, D2 to 1),
            gridTodo("p2-origin-d1-eff-main", origin = D1, effective = MAIN) to mapOf(MAIN to 1, D1 to 0, D2 to 0),
            gridTodo("p2-supervisor-d1", origin = MAIN, supervisor = D1) to mapOf(MAIN to 1, D1 to 0, D2 to 0),
        )
        for ((base, expected) in cases) {
            for (nonDirect in listOf(false, true)) {
                val id = if (nonDirect) "${base.id}-req" else base.id
                val todo = base.copy(
                    id = id,
                    agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-$id", linkedAt = at)),
                )
                val session = Session(machineId = MAKING, sessionId = "s-$id", state = "needs_you", status = "blocked", updatedAt = at, stateSince = at)
                val interactions = if (nonDirect) {
                    listOf(Interaction("ix-$id", MAKING, "s-$id", kind = "question", delegating = true, createdAt = at))
                } else {
                    emptyList()
                }
                val counts = listOf(MAIN, D1, D2).associateWith { countOn(it, listOf(todo), listOf(session), interactions) }
                assertEquals("$id $counts", 1, counts.values.sum())
                for ((surface, want) in expected) assertEquals("$id $surface $counts", want, counts.getValue(surface))
            }
        }
    }

    @Test fun mainCarriedParentFoldsD1ChildAndOutOfScopeParentDoesNotHideIt() {
        // A Main-carried parent folds its D1 child and stays conserved across Main and D1.
        val carriedCases = listOf(
            gridTodo("parent-card", origin = MAIN, conversationId = D1) to "card",
            gridTodo("parent-slot", origin = MAIN, conversationId = D1) to "plan_slot",
            gridTodo("parent-eff-main", origin = D1, effective = MAIN) to "none",
        )
        for ((baseParent, membership) in carriedCases) {
            val parentId = baseParent.id
            val childId = "child-$parentId"
            val parent = baseParent.copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-$parentId", linkedAt = at)))
            val child = gridTodo(
                id = childId,
                origin = D1,
                partOf = parentId,
                view = null,
                ask = activeAsk(),
                supervision = needsUser().copy(supervisor = D1),
            )
            val session = Session(machineId = MAKING, sessionId = "s-$parentId", state = "needs_you", status = "blocked", updatedAt = at, stateSince = at)
            val plans = if (membership == "plan_slot") planMembership(parentId) else emptyList()
            val feed = if (membership == "card") cardMembership(parentId) else emptyList()
            val main = countOn(MAIN, listOf(parent, child), listOf(session))
            val d1 = countOn(D1, listOf(parent, child), listOf(session), plans = plans, feed = feed)
            assertEquals("$parentId main $main d1 $d1", 1, main)
            assertEquals("$parentId main $main d1 $d1", 0, d1)
            val d1Rows = listedOn(D1, listOf(parent, child), listOf(session), emptyList())
            assertFalse("$parentId D1 child folded: $d1Rows", "task:$childId" in d1Rows)
        }

        // An out-of-scope waiting parent does not swallow its D1 child.
        val outsideParent = gridTodo(
            id = "parent-outside",
            origin = "other",
        ).copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-outside", linkedAt = at)))
        val child = gridTodo(
            id = "child-under-outside",
            origin = D1,
            partOf = "parent-outside",
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        val outsideRows = listedOn(D1, listOf(outsideParent, child))
        assertFalse("out-of-scope parent listed: $outsideRows", "task:parent-outside" in outsideRows)
        assertTrue("D1 child hidden: $outsideRows", "task:child-under-outside" in outsideRows)
        assertEquals(1, countOn(D1, listOf(outsideParent, child)))
        assertEquals(0, countOn(MAIN, listOf(outsideParent, child)))
        // A parked parent counts nowhere and its active child surfaces once on its own surface.
        val parkedParent = gridTodo("parent-parked", origin = MAIN).copy(
            view = TodoSummary(phase = TodoPhase.Waiting, section = TodoListSection.Waiting, reason = TodoReason.Parked, rank = 0),
            supervision = Supervision(supervisor = MAIN, state = "parked", updatedAt = at),
            agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-parked", linkedAt = at)),
        )
        val parkedChild = gridTodo(
            id = "child-parked",
            origin = D1,
            partOf = "parent-parked",
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        assertEquals(0, countOn(MAIN, listOf(parkedParent, parkedChild)))
        assertEquals(1, countOn(D1, listOf(parkedParent, parkedChild)))
        assertFalse("task:parent-parked" in listedOn(MAIN, listOf(parkedParent, parkedChild)))
    }

    @Test fun quietParentAndDockPipelineParentDoNotSwallowTheirChild() {
        val quietParent = gridTodo(
            id = "quiet-parent",
            origin = D1,
            quiet = true,
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        val quietChild = gridTodo(
            id = "quiet-child",
            origin = D1,
            partOf = "quiet-parent",
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        assertEquals(1, countOn(D1, listOf(quietParent, quietChild)))
        val quietEntries = assistantEntries(D1, MAIN, listOf(quietParent, quietChild), emptyList(), emptyList(), emptyList(), emptyList(), now).needsYou
        assertTrue(quietEntries.any { it.key == "task:quiet-parent" && (it as NeedsYouEntry.Task).listedNotCounted })
        assertTrue(quietEntries.any { it.key == "task:quiet-child" && !(it as NeedsYouEntry.Task).listedNotCounted })

        val dockParent = gridTodo(id = "dock-parent", origin = "", view = null).copy(rolePipeline = rolePipelineSummary())
        val dockChild = gridTodo(
            id = "dock-child",
            origin = MAIN,
            partOf = "dock-parent",
            view = null,
            ask = activeAsk(),
            supervision = needsUser(),
        )
        val mainEntries = assistantEntries(MAIN, MAIN, listOf(dockParent, dockChild), emptyList(), emptyList(), emptyList(), emptyList(), now)
        assertTrue(mainEntries.needsYou.any { it.key == "task:dock-parent" && (it as NeedsYouEntry.Task).listedNotCounted })
        assertTrue(mainEntries.needsYou.any { it.key == "task:dock-child" && !(it as NeedsYouEntry.Task).listedNotCounted })
        assertEquals(1, trayNeedsYou(MAIN, mainEntries, emptyList(), emptyList(), groupByOrigin = false).count)
        assertTrue(dockParent.rolePipelineDockOwnsCount(hasLiveAsk = false))
    }

    @Test fun outOfScopeMainParentKeepsMainChildAndSuppressedParentNeverHidesChild() {
        // A Main-listed uncounted parent from another scope must not swallow a Main-owned active child.
        val foreignParent = gridTodo(
            id = "parent-foreign",
            origin = D1,
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        val mainChild = gridTodo(
            id = "child-main",
            origin = MAIN,
            partOf = "parent-foreign",
            view = null,
            ask = activeAsk(),
            supervision = needsUser(),
        )
        val mainEntries = assistantEntries(MAIN, MAIN, listOf(foreignParent, mainChild), emptyList(), emptyList(), emptyList(), emptyList(), now)
        val foreignRow = mainEntries.needsYou.first { it.key == "task:parent-foreign" } as NeedsYouEntry.Task
        val childRow = mainEntries.needsYou.first { it.key == "task:child-main" } as NeedsYouEntry.Task
        assertTrue("out-of-scope Main parent listed-not-counted", foreignRow.listedNotCounted)
        assertFalse("Main child stays counted", childRow.listedNotCounted)
        val mainTray = trayNeedsYou(MAIN, mainEntries, emptyList(), emptyList(), groupByOrigin = true)
        assertEquals(1, mainTray.count)
        assertEquals(2, mainTray.rows.size)
        assertEquals(listOf(MAIN, D1), mainTray.groups.map { it.conversation })
        assertEquals(1, countOn(D1, listOf(foreignParent, mainChild)))
        assertEquals(1, countOn(MAIN, listOf(foreignParent, mainChild)))

        // A suppressed parent never hides its active child.
        val deferredParent = gridTodo(
            id = "parent-deferred",
            origin = D1,
            view = needsYouView(),
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        ).copy(decisionLater = TodoDecisionLater(roundAt = at, laterUntil = later, receipt = "later-1"))
        val activeChild = gridTodo(
            id = "child-active",
            origin = D1,
            partOf = "parent-deferred",
            view = null,
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        )
        val d1Entries = assistantEntries(D1, MAIN, listOf(deferredParent, activeChild), emptyList(), emptyList(), emptyList(), emptyList(), now)
        assertEquals(listOf("task:child-active"), d1Entries.needsYou.map { it.key })
        assertEquals(1, countOn(D1, listOf(deferredParent, activeChild)))
        assertEquals(0, countOn(MAIN, listOf(deferredParent, activeChild)))
    }

    @Test fun liveAgentQuestionAndHeldDeliveryStepsAreCarriedByVisibleParent() {
        // A child with a live Agent question is carried.
        val parent = gridTodo("parent-live", origin = D1, view = null, ask = activeAsk(), supervision = needsUser().copy(supervisor = D1))
        val child = gridTodo("child-live", origin = D1, partOf = "parent-live", view = null).copy(
            agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-child-live", linkedAt = at)),
        )
        val ask = Interaction("ix-child-live", MAKING, "s-child-live", kind = "question", createdAt = at)
        val rows = listedOn(D1, listOf(parent, child), emptyList(), listOf(ask))
        assertFalse("child with live question not carried: $rows", "task:child-live" in rows)
        assertTrue("parent missing: $rows", "task:parent-live" in rows)
        assertEquals(1, countOn(D1, listOf(parent, child), emptyList(), listOf(ask)))

        // A child with an authoritative needs-you view or Core phase is carried.
        val viewChild = gridTodo("child-view", origin = D1, partOf = "parent-live", view = needsYouView(reason = TodoReason.AgentAsks))
            .copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-child-view", linkedAt = at)))
        val viewSession = Session(machineId = MAKING, sessionId = "s-child-view", state = "needs_you", status = "blocked", updatedAt = at, stateSince = at)
        assertFalse("task:child-view" in listedOn(D1, listOf(parent, viewChild), listOf(viewSession)))
        assertEquals(1, countOn(D1, listOf(parent, viewChild), listOf(viewSession)))

        val coreChild = gridTodo(
            "child-core",
            origin = D1,
            partOf = "parent-live",
            view = null,
        ).copy(phase = CoreTaskPhase.NeedsYou, needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision))
        assertEquals(1, countOn(D1, listOf(parent, coreChild)))

        // A child with only a held delivery approval is carried.
        val heldChild = gridTodo("child-held", origin = D1, partOf = "parent-live", view = null).copy(
            delivery = TodoDelivery(state = "pr", gate = "Merge", unblock = "user", at = at),
        )
        assertEquals(1, countOn(D1, listOf(parent, heldChild)))
        assertFalse("task:child-held" in listedOn(D1, listOf(parent, heldChild)))
    }

    private fun pipelineTodo(
        id: String,
        origin: String = "",
        attention: RolePipelineAttentionState = RolePipelineAttentionState.OwnerActionRequired,
        ownerAction: Boolean? = true,
        visibleInDock: Boolean? = true,
        state: RolePipelineState = RolePipelineState.NeedsUser,
        effective: RolePipelineEffectiveState = RolePipelineEffectiveState.NeedsUser,
    ): Todo = Todo(
        id = id,
        title = "Pipeline $id",
        origin = origin,
        createdAt = at,
        updatedAt = at,
        rolePipeline = RolePipelineSummary(
            state = state,
            effectiveState = effective,
            attentionState = attention,
            ownerActionRequired = ownerAction,
            visibleInDock = visibleInDock,
            current = 1,
            total = 1,
            reworkRounds = 0,
            maxReworkRounds = 1,
            stages = emptyList(),
            updatedAt = at,
        ),
    )

    @Test fun pipelineOwnerActionCountsOnceOnOwningSurfaceAndSuppressionsHold() {
        // A scope-homed cardless pipeline counts once on its owning tray, never on the dock.
        val homed = pipelineTodo("p-homed", origin = MAIN)
        val homedEntries = assistantEntries(MAIN, MAIN, listOf(homed), emptyList(), emptyList(), emptyList(), emptyList(), now)
        assertTrue(homedEntries.needsYou.any { it.key == "task:p-homed" && !(it as NeedsYouEntry.Task).listedNotCounted })
        assertEquals(1, trayNeedsYou(MAIN, homedEntries, emptyList(), emptyList(), groupByOrigin = false).count)
        assertFalse(homed.rolePipelineDockOwnsCount(hasLiveAsk = false))

        // A dock-owned cardless pipeline is listed but uncounted on the tray and counted once by the dock.
        val docked = pipelineTodo("p-docked")
        val dockedEntries = assistantEntries(MAIN, MAIN, listOf(docked), emptyList(), emptyList(), emptyList(), emptyList(), now)
        assertTrue(dockedEntries.needsYou.any { it.key == "task:p-docked" && (it as NeedsYouEntry.Task).listedNotCounted })
        assertEquals(0, trayNeedsYou(MAIN, dockedEntries, emptyList(), emptyList(), groupByOrigin = false).count)
        assertTrue(docked.rolePipelineDockOwnsCount(hasLiveAsk = false))

        // A dock-owned pipeline with a live direct ask counts on the tray only, never additively on the dock.
        val liveDocked = pipelineTodo("p-live-dock").copy(
            agents = listOf(TodoAgent(machineId = MAKING, sessionId = "s-live", linkedAt = at)),
        )
        val liveAsk = Interaction("ix-live", MAKING, "s-live", kind = "question", createdAt = at)
        val liveEntries = assistantEntries(MAIN, MAIN, listOf(liveDocked), emptyList(), listOf(liveAsk), emptyList(), emptyList(), now)
        assertEquals(1, trayNeedsYou(MAIN, liveEntries, emptyList(), emptyList(), groupByOrigin = false).count)
        val hasLiveAsk = liveDocked.activeAgents.any { agent -> liveAsk.sessionKey == agent.key && !liveAsk.delegating }
        assertFalse(liveDocked.rolePipelineDockOwnsCount(hasLiveAsk = hasLiveAsk))

        // Suppressed pipelines count nowhere and are not listed, on either the tray or the dock.
        val suppressed = listOf(
            "briefing" to pipelineTodo("p-briefing").copy(
                view = needsYouView(reason = TodoReason.CanWait),
                ask = activeAsk(forBriefing = true),
                supervision = needsUser(),
            ),
            "dismissed" to pipelineTodo("p-dismissed").copy(
                view = needsYouView(),
                ask = activeAsk(),
                supervision = needsUser(),
                decisionReview = DecisionReview(reviewAt = at, dismissalId = "dismiss-1"),
            ),
            "deferred" to pipelineTodo("p-deferred").copy(
                view = needsYouView(),
                ask = activeAsk(),
                supervision = needsUser(),
                decisionLater = TodoDecisionLater(roundAt = at, laterUntil = later, receipt = "later-1"),
            ),
            "recheck" to pipelineTodo("p-recheck").copy(
                view = needsYouView(),
                ask = activeAsk(),
                supervision = needsUser(),
                freshness = "recheck",
            ),
            "superseded" to pipelineTodo("p-superseded").copy(
                failedStartSuperseded = true,
                startError = "Worker failed to boot",
                doneAt = at,
            ),
        )
        for ((label, todo) in suppressed) {
            val entries = assistantEntries(MAIN, MAIN, listOf(todo), emptyList(), emptyList(), emptyList(), emptyList(), now)
            assertFalse("$label listed: ${entries.needsYou.map { it.key }}", entries.needsYou.any { it.key == "task:${todo.id}" })
            assertEquals("$label tray count", 0, trayNeedsYou(MAIN, entries, emptyList(), emptyList(), groupByOrigin = false).count)
            assertFalse("$label dock", todo.rolePipelineDockOwnsCount(hasLiveAsk = false))
        }

        // A Can wait pipeline decision stays listed but uncounted on the tray and never owned by the dock.
        val canWaitPipeline = pipelineTodo("p-can-wait").copy(
            view = needsYouView(section = TodoListSection.CanWait, reason = TodoReason.CanWait).copy(canWait = true),
            ask = activeAsk(forBriefing = true),
            supervision = needsUser(),
        )
        val canWaitEntries = assistantEntries(MAIN, MAIN, listOf(canWaitPipeline), emptyList(), emptyList(), emptyList(), emptyList(), now)
        val canWaitRow = canWaitEntries.needsYou.single() as NeedsYouEntry.Task
        assertEquals("task:p-can-wait", canWaitRow.key)
        assertTrue(canWaitRow.listedNotCounted)
        assertEquals(0, trayNeedsYou(MAIN, canWaitEntries, emptyList(), emptyList(), groupByOrigin = false).count)
        assertFalse(canWaitPipeline.rolePipelineDockOwnsCount(hasLiveAsk = false))

        // Attention that is automatic, terminal or not visible in the dock is never an owner request.
        val notOwner = listOf(
            pipelineTodo("p-auto", origin = MAIN, attention = RolePipelineAttentionState.AutoProcessing, ownerAction = false, state = RolePipelineState.Running, effective = RolePipelineEffectiveState.Running),
            pipelineTodo("p-terminal", origin = MAIN, attention = RolePipelineAttentionState.Terminal, ownerAction = false, state = RolePipelineState.Completed, effective = RolePipelineEffectiveState.Completed),
            pipelineTodo("p-hidden", origin = MAIN, visibleInDock = false),
        )
        for (todo in notOwner) {
            val entries = assistantEntries(MAIN, MAIN, listOf(todo), emptyList(), emptyList(), emptyList(), emptyList(), now)
            assertFalse("${todo.id} listed", entries.needsYou.any { it.key == "task:${todo.id}" })
            assertFalse("${todo.id} dock", todo.rolePipelineDockOwnsCount(hasLiveAsk = false))
        }
    }

    @Test fun archivedSessionsExcludedAndBotHomesTallied() {
        val archived = badgeSession("archived", countedView(cards = 1, counted = true), archived = true)
        val archivedCard = badgeCard("archived")
        val map = mapOf(archived.key to archived)
        assertEquals(emptyList<Interaction>(), needsYouCards(listOf(archivedCard), map))
        assertEquals(emptyList<Session>(), needsYouWaiting(listOf(archived)))
        val archivedRows = needsYouRows(needsYouCards(listOf(archivedCard), map), needsYouWaiting(listOf(archived)))
        assertTrue(archivedRows.isEmpty())
        assertEquals(emptyList<persona.core.domain.sort.NeedsYouRow>(), needsYouBadgeRows(archivedRows, map, AgentPreferences()))
        assertEquals(0, needsYouBadge(archivedRows, map, AgentPreferences()))
        assertEquals(0, needsYouBotHomes(archivedRows, map, AgentPreferences()))

        val botHome = badgeSession("bot-home", countedView(cards = 1, counted = true), bot = SessionBot("bot-1", "Bot", home = true))
        val ordinary = badgeSession("work", countedView(cards = 1, counted = true))
        val nonHomeBot = badgeSession("bot-run", countedView(cards = 1, counted = true), bot = SessionBot("bot-1", "Bot", home = false))
        val sessions = listOf(botHome, ordinary, nonHomeBot)
        val cards = listOf(badgeCard("bot-home"), badgeCard("work"), badgeCard("bot-run"))
        val sessionMap = sessions.associateBy { it.key }
        val rows = needsYouRows(needsYouCards(cards, sessionMap), needsYouWaiting(sessions))
        assertEquals(3, rows.size)
        assertEquals(3, needsYouBadgeRows(rows, sessionMap, AgentPreferences()).size)
        assertEquals(3, needsYouBadge(rows, sessionMap, AgentPreferences()))
        assertEquals(1, needsYouBotHomes(rows, sessionMap, AgentPreferences()))
        assertEquals(persona.core.domain.sort.NeedsYouBadgeTally(count = 3, botHomes = 1), needsYouBadgeTally(rows, sessionMap, AgentPreferences()))
    }

    @Test fun quietTaskListedNotCountedAndRoutesToSupervisor() {
        val quiet = gridTodo(
            id = "quiet",
            origin = MAIN,
            quiet = true,
            view = needsYouView(),
            ask = activeAsk(),
            supervision = needsUser(),
        )
        val entries = assistantEntries(MAIN, MAIN, listOf(quiet), emptyList(), emptyList(), emptyList(), emptyList(), now)
        val row = entries.needsYou.single() as NeedsYouEntry.Task
        assertEquals("task:quiet", row.key)
        assertTrue(row.listedNotCounted)
        val tray = trayNeedsYou(MAIN, entries, emptyList(), emptyList(), groupByOrigin = false)
        assertEquals(0, tray.count)
        assertEquals(1, tray.rows.size)

        // An explicit owner delivery approval on a quiet task stays counted once on its supervisor surface.
        val delivery = quiet.copy(
            id = "quiet-delivery",
            delivery = TodoDelivery(state = "pr", gate = "Approve", unblock = "user", at = at),
            supervision = Supervision(supervisor = D1, state = "user_check", updatedAt = at),
        )
        assertEquals(0, countOn(MAIN, listOf(delivery)))
        assertEquals(1, countOn(D1, listOf(delivery)))
        val mainRow = assistantEntries(MAIN, MAIN, listOf(delivery), emptyList(), emptyList(), emptyList(), emptyList(), now).needsYou.single() as NeedsYouEntry.Task
        assertTrue(mainRow.listedNotCounted)
        val d1Row = assistantEntries(D1, MAIN, listOf(delivery), emptyList(), emptyList(), emptyList(), emptyList(), now).needsYou.single() as NeedsYouEntry.Task
        assertFalse(d1Row.listedNotCounted)

        // A quiet decision without a delivery hold stays suppressed on owner-attention surfaces.
        val quietDecision = gridTodo(
            id = "quiet-decision",
            origin = D1,
            quiet = true,
            view = needsYouView(),
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = MAIN),
        )
        assertEquals(0, countOn(D1, listOf(quietDecision)))
        assertEquals(0, countOn(MAIN, listOf(quietDecision)))
    }

    @Test fun listedNotCountedAskingRowsStayOutOfCount() {
        // A quiet task with a live card stays listed (asking) but uncounted on its owner surface.
        val quietAgent = "s-quiet-asks"
        val quietAsks = gridTodo(
            id = "quiet-asks",
            origin = MAIN,
            quiet = true,
            view = needsYouView(),
            ask = activeAsk(),
            supervision = needsUser(),
        ).copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = quietAgent, linkedAt = at)))
        val quietCard = Interaction("ix-quiet-asks", MAKING, quietAgent, kind = "question", createdAt = at)
        val quietEntries = assistantEntries(MAIN, MAIN, listOf(quietAsks), emptyList(), listOf(quietCard), emptyList(), emptyList(), now)
        val quietTray = trayNeedsYou(MAIN, quietEntries, listOf(quietCard), emptyList(), groupByOrigin = false)
        val quietEntry = quietTray.asking.single() as NeedsYouEntry.Task
        assertEquals("task:quiet-asks", quietEntry.key)
        assertTrue(quietEntry.listedNotCounted)
        assertEquals(0, quietTray.count)

        // An out-of-scope task with a live card stays listed-not-counted on Main and counts once on D1.
        val foreignAgent = "s-foreign-asks"
        val foreign = gridTodo(
            id = "foreign-asks",
            origin = D1,
            view = needsYouView(),
            ask = activeAsk(),
            supervision = needsUser().copy(supervisor = D1),
        ).copy(agents = listOf(TodoAgent(machineId = MAKING, sessionId = foreignAgent, linkedAt = at)))
        val foreignCard = Interaction("ix-foreign-asks", MAKING, foreignAgent, kind = "question", createdAt = at)
        val mainEntries = assistantEntries(MAIN, MAIN, listOf(foreign), emptyList(), listOf(foreignCard), emptyList(), emptyList(), now)
        val mainTray = trayNeedsYou(MAIN, mainEntries, listOf(foreignCard), emptyList(), groupByOrigin = false)
        val mainEntry = mainTray.asking.single() as NeedsYouEntry.Task
        assertEquals("task:foreign-asks", mainEntry.key)
        assertTrue(mainEntry.listedNotCounted)
        assertEquals(0, mainTray.count)
        assertEquals(1, mainTray.rows.size)
        assertEquals(1, countOn(D1, listOf(foreign), emptyList(), listOf(foreignCard)))
        assertEquals(0, countOn(MAIN, listOf(foreign), emptyList(), listOf(foreignCard)))
    }

    @Test fun suppressedHomeLessPipelinesAreNeverDockOwnedOrListed() {
        val variants = listOf(
            "briefing_held" to pipelineTodo("p-suppress-briefing").copy(
                view = needsYouView(reason = TodoReason.CanWait),
                ask = activeAsk(forBriefing = true),
            ),
            "can_wait" to pipelineTodo("p-suppress-can-wait").copy(
                view = needsYouView(section = TodoListSection.CanWait, reason = TodoReason.CanWait).copy(canWait = true),
                ask = activeAsk(forBriefing = true),
            ),
            "dismissed" to pipelineTodo("p-suppress-dismissed").copy(
                view = needsYouView(),
                ask = activeAsk(),
                decisionReview = DecisionReview(reviewAt = at, dismissalId = "dismiss-1"),
            ),
            "later" to pipelineTodo("p-suppress-later").copy(
                view = needsYouView(),
                ask = activeAsk(),
                decisionLater = TodoDecisionLater(roundAt = at, laterUntil = later, receipt = "later-1"),
            ),
            "recheck" to pipelineTodo("p-suppress-recheck").copy(
                view = needsYouView(),
                ask = activeAsk(),
                freshness = "recheck",
            ),
            "superseded" to pipelineTodo("p-suppress-superseded").copy(
                failedStartSuperseded = true,
                startError = "Worker failed to boot",
                doneAt = at,
            ),
        )
        for ((label, todo) in variants) {
            assertNull("$label supervision should be absent", todo.supervision)
            assertEquals("$label scope home", "", todo.todoScopeHome())
            assertFalse("$label has scope home", todo.rolePipelineHasScopeHome())
            val entries = assistantEntries(MAIN, MAIN, listOf(todo), emptyList(), emptyList(), emptyList(), emptyList(), now)
            val tray = trayNeedsYou(MAIN, entries, emptyList(), emptyList(), groupByOrigin = false)
            assertEquals("$label tray count", 0, tray.count)
            assertFalse("$label dock", todo.rolePipelineDockOwnsCount(hasLiveAsk = false))
            if (label == "can_wait") {
                val row = entries.needsYou.single() as NeedsYouEntry.Task
                assertEquals("task:p-suppress-can-wait", row.key)
                assertTrue(row.listedNotCounted)
            } else {
                assertEquals("$label listed", emptyList<String>(), entries.needsYou.map { it.key })
            }
        }
    }

    @Test fun decisionLaterSuppressesAcrossOffsetAndUtcRounds() {
        val todo = JsonCodec.decodeFromString(
            Todo.serializer(),
            """
            {
              "id":"deferred-offset",
              "title":"Deferred",
              "origin":"main",
              "created_at":"$at",
              "updated_at":"$at",
              "view":{"phase":"needs_you","section":"needs_you","reason":"owner_decides","rank":0},
              "ask":{"outcome":"decide","verdict":"Choose","asked_at":"2026-12-27T18:00:00+08:00"},
              "supervision":{"supervisor":"main","state":"needs_user","updated_at":"$at","reviews":[{"at":"$at","verdict":"needs_user"}]},
              "decision_later":{"round_at":"2026-12-27T10:00:00Z","later_until":"2099-01-01T00:00:00Z","receipt":"later-1"}
            }
            """.trimIndent(),
        )
        assertNotNull(todo.activeDecisionLater())
        assertEquals(0, countOn(MAIN, listOf(todo)))
        assertFalse(listedOn(MAIN, listOf(todo)).contains("task:deferred-offset"))
        val otherRound = todo.copy(ask = todo.ask?.copy(askedAt = "2026-12-27T03:00:00Z"))
        assertNull(otherRound.activeDecisionLater())
        assertEquals(1, countOn(MAIN, listOf(otherRound)))
    }

    @Test fun countsViewUnknownStaysUnknownAndOptionalAbsenceKeepsRequiredCounts() {
        val unknown = parseCountsView(buildJsonObject {
            put("epoch", "u8")
            put("rev", 1)
            put("as_of", 1)
            put("build", "u8-contract")
            put("counts", buildJsonObject {})
        })
        assertNotNull(unknown)
        assertNull(agentsNeedsYouCount(mapOf("hub" to mapOf("m1" to unknown!!)), "hub", setOf(CountsViewFeature), null, "m1"))

        val withAgents = parseCountsView(buildJsonObject {
            put("epoch", "u8")
            put("rev", 1)
            put("as_of", 1)
            put("build", "u8-contract")
            put("counts", buildJsonObject {
                put("agents_needs_you", buildJsonObject { put("n", 2) })
            })
        })
        assertNotNull(withAgents)
        val roster = ManagerRoster(
            managers = listOf(HubManager("m1", "Manager", online = true, isDefault = true, countsView = true)),
            defaultId = "m1",
        )
        assertEquals(2, agentsNeedsYouCount(mapOf("hub" to mapOf("m1" to withAgents!!)), "hub", setOf(CountsViewFeature), roster, "m1"))
        // Optional inbox_unread is absent; the required agents_needs_you stays available.
        assertEquals(2, withAgents.counts.agentsNeedsYou?.n)
        assertNull(withAgents.counts.todosNeedsYou)
        val required = withAgents.counts.agentsNeedsYou
        assertNotNull(required)
    }
}
