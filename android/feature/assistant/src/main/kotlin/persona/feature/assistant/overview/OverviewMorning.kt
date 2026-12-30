package persona.feature.assistant.overview

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import java.time.Instant
import java.time.LocalDate
import java.time.ZonedDateTime
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.FeedItem
import persona.core.contracts.Machine
import persona.core.contracts.MetricsDashboard
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeOverview
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.MachineMetricsApi
import persona.core.contracts.api.PersonalTodoCalendar
import persona.core.contracts.api.PersonalTodoCalendarQuery
import persona.core.contracts.api.PersonalTodosApi
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledRunPhase
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.parseTime
import persona.feature.assistant.proactive.conversation
import persona.feature.assistant.validDates

/** The last good value remains visible during a refresh of the same assistant and day. */
internal class MorningRead<T> {
    var value by mutableStateOf<T?>(null)
    var failed by mutableStateOf(false)
    var denied by mutableStateOf(false)
    suspend fun load(read: suspend () -> T) {
        try {
            val result = withContext(Dispatchers.IO) { read() }
            currentCoroutineContext().ensureActive()
            value = result
            failed = false
            denied = false
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            currentCoroutineContext().ensureActive()
            // An explicit access refusal invalidates data kept across transient network failures.
            val refusal = hubCodedFailure(error)
            if (refusal?.status == 401 || refusal?.status == 403 || refusal?.code == "kb_disabled") {
                denied = true
                value = null
            }
            failed = true
        }
    }
}

internal data class ComputerSummary(
    val online: Int, val total: Int, val cpu: Double?, val memory: Double?, val offline: Machine?,
)

/** Match the Computers page's fresh samples and the iPhone's core- and byte-weighted presentation. */
internal fun computerSummary(machines: List<Machine>, dashboard: MetricsDashboard?, now: Instant): ComputerSummary {
    val metrics = dashboard?.machines.orEmpty().associateBy { it.machineId }
    var cpu = 0.0
    var cores = 0
    var used = 0.0
    var capacity = 0.0
    val online = machines.filter { it.online }
    online.forEach { machine ->
        val reading = metrics[machine.id]?.takeIf { it.online } ?: return@forEach
        val latest = reading.latest?.takeIf { now.epochSecond - it.t in 0..30 } ?: return@forEach
        latest.cpu?.takeIf { it.isFinite() }?.let { percent ->
            val weight = reading.system?.cores?.takeIf { it > 0 } ?: machine.system?.cores?.coerceAtLeast(1) ?: 1
            cpu += weight * percent
            cores += weight
        }
        val bytes = latest.memTotal?.takeIf { it > 0 } ?: reading.system?.memory?.takeIf { it > 0 } ?: machine.system?.memory
        val inUse = latest.memUsed
        if (bytes != null && bytes > 0 && inUse != null && inUse >= 0) {
            used += inUse
            capacity += bytes
        }
    }
    return ComputerSummary(online.size, machines.size, if (cores == 0) null else cpu / cores,
        if (capacity == 0.0) null else 100 * used / capacity, machines.firstOrNull { !it.online })
}

internal enum class AgendaKind { Meeting, Personal, Task, Routine }

internal data class AgendaItem(
    val kind: AgendaKind,
    val id: String,
    val title: String,
    val start: Instant?,
    val end: Instant? = null,
    val phase: ScheduledRunPhase? = null,
    val chat: SessionKey? = null,
    val eventId: String? = null,
) {
    val key get() = "agenda:$kind:$id"
    fun ongoing(now: Instant) = start != null && start <= now && end != null && end > now
}

internal enum class CalendarStatus { Checking, Ready, Synced, Incomplete, Unavailable }

internal data class DayMeetings(val status: CalendarStatus, val items: List<AgendaItem>)

/** Read the same authorized event list as Knowledge. Never visit a chat or trigger a Today write. */
internal suspend fun syncedMeetings(repository: KnowledgeRepository, manager: TaskManagerID, now: ZonedDateTime) =
    withContext(RequestManager(manager.raw)) {
        calendarEntries(repository.list(KnowledgeKind.Events).items, now)
    }

internal fun calendarEntries(entries: List<KnowledgeEntry>, now: ZonedDateTime): DayMeetings {
    var status = CalendarStatus.Synced
    val timed = entries.mapNotNull { entry ->
        if (entry.kind != KnowledgeKind.Events.wire) return@mapNotNull null
        val start = parseTime(entry.startAt)
        if (start == null) {
            // This event could fall on any day. Its update time says nothing about its start.
            status = CalendarStatus.Incomplete
            return@mapNotNull null
        }
        if (entry.id.isBlank() || entry.name.isBlank()) return@mapNotNull null
        AgendaItem(AgendaKind.Meeting, "event:${entry.id}", entry.name, start, parseTime(entry.endAt), eventId = entry.id)
    }
    return DayMeetings(status, timed.filter { it.overlapsDay(now) })
}

private fun AgendaItem.overlapsDay(now: ZonedDateTime): Boolean {
    val day = now.toLocalDate()
    val from = day.atStartOfDay(now.zone).toInstant()
    val to = day.plusDays(1).atStartOfDay(now.zone).toInstant()
    return start != null && start < to && (start >= from || end != null && end > from)
}

internal fun dayMeetings(
    feed: List<FeedItem>, now: ZonedDateTime, synced: DayMeetings?, checking: Boolean, failed: Boolean,
    denied: Boolean = false,
): DayMeetings {
    if (denied) return DayMeetings(CalendarStatus.Unavailable, emptyList())
    val card = feed.lastOrNull { it.kind == "today" && it.field("date") == now.toLocalDate().toString() }
    val meetings = (card?.body as? JsonObject)?.get("meetings") as? JsonArray
    val cached = meetings?.mapIndexedNotNull { index, value ->
        val meeting = value as? JsonObject ?: return@mapIndexedNotNull null
        fun field(key: String) = (meeting[key] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
        val time = parseTime(field("start")) ?: return@mapIndexedNotNull null
        val title = field("title")?.takeIf(String::isNotBlank) ?: return@mapIndexedNotNull null
        AgendaItem(AgendaKind.Meeting, "${card.id}:$index", title, time, parseTime(field("end")))
    }.orEmpty()
    val status = when {
        failed -> CalendarStatus.Unavailable
        synced != null -> synced.status
        card?.field("calendar") == "ready" -> CalendarStatus.Ready
        card?.field("calendar") == "unavailable" -> CalendarStatus.Unavailable
        checking || card?.field("calendar") == "reading" -> CalendarStatus.Checking
        else -> CalendarStatus.Unavailable
    }
    // Today has no event IDs and can abbreviate titles. Prefer a matching entry with a detail route.
    val saved = synced?.items.orEmpty()
    return DayMeetings(status, saved + cached.filter { row ->
        row.overlapsDay(now) && saved.none {
            it.start == row.start && it.end == row.end &&
                (it.title == row.title || row.title.endsWith("…") && it.title.startsWith(row.title.dropLast(1)))
        }
    })
}

internal fun nextMeeting(agenda: List<AgendaItem>, now: Instant): AgendaItem? =
    agenda.firstOrNull { it.kind == AgendaKind.Meeting && (it.ongoing(now) || it.start != null && it.start > now) }

internal fun todayAgenda(
    now: ZonedDateTime, meetings: List<AgendaItem>, todos: List<Todo>, personal: PersonalTodoCalendar?,
    routines: List<ScheduledTask>, runs: List<Run>,
): List<AgendaItem> {
    val day = now.toLocalDate()
    fun today(at: Instant) = at.atZone(now.zone).toLocalDate() == day
    val personalIds = personal?.entries.orEmpty().mapTo(HashSet()) { it.id.raw }
    val latest = runs.filter { it.refId.isNotBlank() }.groupBy { it.refId }.mapValues { (_, history) ->
        history.maxByOrNull { parseTime(it.at) ?: Instant.MIN }
    }
    return buildList {
        addAll(meetings)
        for (entry in personal?.entries.orEmpty()) {
            if (entry.day != day.toString() || entry.done) continue
            val start = if (entry.allDay) null else parseTime(entry.dueAt) ?: continue
            add(AgendaItem(AgendaKind.Personal, entry.id.raw, entry.title, start))
        }
        for (todo in todos) {
            if (todo.isCancelled || todo.isDone || todo.id in personalIds) continue
            val start = parseTime(todo.dueAt)
            if (start?.let(::today) ?: (todo.dueDay == day)) {
                add(AgendaItem(AgendaKind.Task, todo.id, todo.title, start))
            }
        }
        for (task in routines) {
            if (!task.enabled) continue
            val times = task.nextRuns.ifEmpty { listOfNotNull(task.nextRun) }
            for (raw in times) {
                val at = parseTime(raw) ?: continue
                if (today(at) && at != parseTime(task.skipNextAt)) {
                    add(AgendaItem(AgendaKind.Routine, "${task.id}:$at", task.title, at))
                }
            }
            val run = latest[task.id]
            val runAt = parseTime(run?.at)
            val lastAt = parseTime(task.lastPhaseAt) ?: parseTime(task.lastRun)
            val recorded = run?.takeIf { runAt != null && (lastAt == null || runAt >= lastAt) }
            val at = (if (recorded != null) runAt else lastAt) ?: continue
            if (today(at)) add(AgendaItem(AgendaKind.Routine, "${task.id}:last", task.title, at,
                phase = recorded?.resolvedPhase ?: task.resolvedLastPhase, chat = recorded?.conversation(null)))
        }
    }.distinctBy { it.key }.sortedBy { it.start }
}

class OverviewMorning internal constructor(
    internal val computers: ComputerSummary,
    internal val days: List<UsageDay>?,
    internal val knowledge: KnowledgeOverview?,
    internal val showKnowledge: Boolean,
    internal val agenda: List<AgendaItem>,
    internal val calendarStatus: CalendarStatus,
    internal val checkingDay: Boolean = false,
    internal val dayFailed: Boolean = false,
    internal val failed: Boolean = false,
    internal val refreshing: Boolean = false,
    internal val refresh: () -> Unit = {},
)

@Composable
fun rememberOverviewMorning(
    scope: String,
    manager: TaskManagerID,
    visible: Boolean,
    machines: List<Machine>,
    metrics: MachineMetricsApi?,
    management: AssistantManagement,
    showKnowledge: Boolean,
    eventsRepository: KnowledgeRepository?,
    connection: ConnectionState,
    personalApi: PersonalTodosApi?,
    todos: List<Todo>,
    feed: List<FeedItem>,
    now: ZonedDateTime,
    onRefresh: () -> Unit,
): OverviewMorning = key(scope, manager, management, showKnowledge, personalApi, now.toLocalDate(), now.zone) {
    val day = now.toLocalDate()
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val dashboard = remember { MorningRead<MetricsDashboard>() }
    val usage = remember { MorningRead<List<UsageDay>>() }
    val knowledge = remember { MorningRead<KnowledgeOverview>() }
    val synced = remember(connection == ConnectionState.Revoked) { MorningRead<DayMeetings>() }
    val calendar = remember { MorningRead<PersonalTodoCalendar>() }
    val tasks = remember { MorningRead<List<ScheduledTask>>() }
    val runs = remember { MorningRead<List<Run>>() }
    var refresh by remember { mutableIntStateOf(0) }
    var refreshing by remember { mutableStateOf(false) }
    if (visible) LaunchedEffect(lifecycle, metrics, eventsRepository, refresh) {
        lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            // The events list spans more than today. Read on entry, reconnect and pull-to-refresh,
            // keeping it out of the frequent machine metrics poll.
            var firstRead = true
            while (true) {
                try {
                    coroutineScope {
                        if (firstRead && eventsRepository != null) launch {
                            synced.load { syncedMeetings(eventsRepository, manager, now) }
                        }
                        if (metrics != null) launch { dashboard.load { metrics.dashboard() } }
                        management.usageHistory?.let { api -> launch { usage.load { api.usageDays(7).validDates().days } } }
                        if (showKnowledge) launch { knowledge.load { management.knowledgeOverview() } }
                        if (personalApi != null) launch {
                            calendar.load { personalApi.calendar(manager, PersonalTodoCalendarQuery(day, day.plusDays(1))) }
                        }
                        launch { tasks.load { management.tasks() } }
                        launch { runs.load { management.runs() } }
                    }
                } finally {
                    refreshing = false
                }
                firstRead = false
                delay(30_000)
            }
        }
    }
    val meetings = remember(feed, synced.value, synced.failed, synced.denied, eventsRepository, connection) {
        val connecting = connection == ConnectionState.Connecting
        dayMeetings(feed, now, synced.value, checking = eventsRepository != null || connecting,
            failed = synced.failed || !connecting && (connection != ConnectionState.Online || showKnowledge && eventsRepository == null),
            denied = synced.denied || connection == ConnectionState.Revoked)
    }
    val events = remember(meetings, todos, calendar.value, tasks.value, runs.value) {
        todayAgenda(now, meetings.items, todos, calendar.value, tasks.value.orEmpty(), runs.value.orEmpty())
    }
    val computers = remember(machines, dashboard.value, now) { computerSummary(machines, dashboard.value, now.toInstant()) }
    OverviewMorning(
        computers, usage.value, knowledge.value, showKnowledge, events,
        calendarStatus = meetings.status,
        checkingDay = meetings.status == CalendarStatus.Checking || (tasks.value == null && !tasks.failed) ||
            (personalApi != null && calendar.value == null && !calendar.failed),
        dayFailed = tasks.failed || calendar.failed || meetings.status == CalendarStatus.Unavailable,
        failed = synced.failed || dashboard.failed || usage.failed || knowledge.failed || calendar.failed || tasks.failed || runs.failed,
        refreshing = refreshing,
        refresh = {
            refreshing = true
            refresh++
            onRefresh()
        },
    )
}
