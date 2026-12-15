package persona.feature.agents

import android.Manifest
import android.content.ActivityNotFoundException
import android.content.ContentUris
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.provider.CalendarContract
import android.provider.Settings
import android.text.format.DateFormat
import androidx.activity.compose.LocalActivityResultRegistryOwner
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.core.designsystem.CalendarTokens
import persona.core.designsystem.FeedbackAction
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JRow
import persona.core.designsystem.JSheet
import persona.core.designsystem.JTag
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.rowPadding
import persona.core.domain.tasks.AxisFoldedGroup
import persona.core.domain.tasks.minutes
import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import java.util.Locale

// Read-only local device calendar event overlay for Android to-dos calendar (#19237 Part 2, aligned with iOS
// `TodoCalendarEvents.swift`). Reads only through `CalendarContract.Instances` on `Dispatchers.IO`; never writes
// back to Android Calendar, and degrades silently to empty when ungranted or disabled.

internal const val TodoCalendarPrefsName = "todos_calendar"
internal const val TodoCalendarShowDeviceEventsKey = "show_device_events"

private const val DeviceEventFillAlpha = 0.14f
private const val DeviceEventBorderAlpha = 0.30f
private const val DeviceEventMinSpanMinutes = 30f
private const val MinutesPerDay = 24f * 60f

/** One read-only occurrence of a local system calendar event. */
internal data class DeviceCalendarEvent(
    /** Stable occurrence key `"<eventId>@<startEpochMillis>"` distinguishing repeating occurrences. */
    val id: String,
    val eventId: Long,
    val title: String,
    val start: Instant,
    val end: Instant,
    val allDay: Boolean,
    /** ARGB color from [CalendarContract.Instances.DISPLAY_COLOR] / [CalendarContract.Instances.CALENDAR_COLOR], or null. */
    val colorArgb: Int?,
    val calendarName: String?,
    val location: String?,
) {
    /** Display color with full alpha, falling back to [fallback] when the calendar has no color. */
    fun resolvedColor(fallback: Color): Color =
        colorArgb?.let { Color(it).copy(alpha = 1f) } ?: fallback

    /** True when this occurrence overlaps [day] in [zone] (end-exclusive, matching CalendarContract). */
    fun spansDay(day: LocalDate, zone: ZoneId): Boolean {
        val dayStart = day.atStartOfDay(zone).toInstant()
        val dayEnd = day.plusDays(1).atStartOfDay(zone).toInstant()
        val effectiveEnd = if (end.isAfter(start)) end else start.plusSeconds(1)
        return start.isBefore(dayEnd) && effectiveEnd.isAfter(dayStart)
    }

    /** Clipped start and end minutes within `[0, 1440]` for rendering on [day]'s 24-hour timeline. */
    fun clippedMinutesOnDay(day: LocalDate, zone: ZoneId): Pair<Float, Float> {
        val dayStart = day.atStartOfDay(zone).toInstant()
        val dayEnd = day.plusDays(1).atStartOfDay(zone).toInstant()
        val startMin = if (!start.isAfter(dayStart)) 0f
        else (Duration.between(dayStart, start).seconds / 60f).coerceIn(0f, MinutesPerDay)
        val endMin = if (!end.isBefore(dayEnd)) MinutesPerDay
        else (Duration.between(dayStart, end).seconds / 60f).coerceIn(startMin, MinutesPerDay)
        return startMin to endMin
    }
}

/** Draw order for device events on a single day: all-day first, then chronological by start, end, title, id. */
internal val DeviceEventDrawOrder: Comparator<DeviceCalendarEvent> =
    compareBy<DeviceCalendarEvent>({ !it.allDay }, { it.start }, { it.end }, { it.title }, { it.id })

/** Pure read-only source of local device calendar events for a half-open `[from, until)` date window. */
internal fun interface DeviceCalendarEventSource {
    suspend fun loadEvents(from: LocalDate, until: LocalDate, zone: ZoneId): List<DeviceCalendarEvent>
}

/** Optional test/preview override for [DeviceCalendarEventSource]; production uses [AndroidDeviceCalendarEventSource]. */
internal val LocalDeviceCalendarEventSource = staticCompositionLocalOf<DeviceCalendarEventSource?> { null }

/** Returns true when `READ_CALENDAR` is currently granted on this device. */
internal fun hasReadCalendarPermission(context: Context): Boolean =
    ContextCompat.checkSelfPermission(context, Manifest.permission.READ_CALENDAR) == PackageManager.PERMISSION_GRANTED

/** Projects one raw `CalendarContract.Instances` row into a [DeviceCalendarEvent], or null if hidden/canceled. */
internal fun projectCalendarInstance(
    eventId: Long,
    title: String?,
    beginMillis: Long,
    endMillis: Long,
    allDay: Boolean,
    displayColor: Int?,
    calendarColor: Int?,
    calendarName: String?,
    location: String?,
    visible: Int? = 1,
    status: Int? = CalendarContract.Events.STATUS_CONFIRMED,
    zone: ZoneId = ZoneId.systemDefault(),
): DeviceCalendarEvent? {
    if (visible == 0) return null
    if (status == CalendarContract.Events.STATUS_CANCELED) return null
    val start: Instant
    val end: Instant
    if (allDay) {
        // Android CalendarContract stores all-day BEGIN/END as UTC midnights (end date exclusive).
        val startDate = Instant.ofEpochMilli(beginMillis).atZone(ZoneOffset.UTC).toLocalDate()
        val rawEndDate = Instant.ofEpochMilli(endMillis).atZone(ZoneOffset.UTC).toLocalDate()
        val endDate = if (rawEndDate.isAfter(startDate)) rawEndDate else startDate.plusDays(1)
        start = startDate.atStartOfDay(zone).toInstant()
        end = endDate.atStartOfDay(zone).toInstant()
    } else {
        start = Instant.ofEpochMilli(beginMillis)
        end = Instant.ofEpochMilli(endMillis.coerceAtLeast(beginMillis))
    }
    return DeviceCalendarEvent(
        id = "$eventId@${start.toEpochMilli()}",
        eventId = eventId,
        title = title?.trim().orEmpty(),
        start = start,
        end = end,
        allDay = allDay,
        colorArgb = displayColor ?: calendarColor,
        calendarName = calendarName?.trim()?.takeIf { it.isNotEmpty() },
        location = location?.trim()?.takeIf { it.isNotEmpty() },
    )
}

/** Indexes [events] onto every day they span within `[from, until)`, sorted by [DeviceEventDrawOrder]. */
internal fun indexDeviceEventsByDay(
    events: List<DeviceCalendarEvent>,
    from: LocalDate,
    until: LocalDate,
    zone: ZoneId,
): Map<LocalDate, List<DeviceCalendarEvent>> {
    if (events.isEmpty() || !until.isAfter(from)) return emptyMap()
    val byDay = linkedMapOf<LocalDate, MutableList<DeviceCalendarEvent>>()
    val windowStart = from.atStartOfDay(zone).toInstant()
    val windowEnd = until.atStartOfDay(zone).toInstant()
    for (event in events) {
        val effectiveEnd = if (event.end.isAfter(event.start)) event.end else event.start.plusSeconds(1)
        if (!event.start.isBefore(windowEnd) || !effectiveEnd.isAfter(windowStart)) continue
        val startDay = event.start.atZone(zone).toLocalDate().let { if (it.isBefore(from)) from else it }
        val lastInclusiveDay = effectiveEnd.minusNanos(1).atZone(zone).toLocalDate()
            .let { if (!it.isBefore(until)) until.minusDays(1) else it }
        var d = startDay
        while (!d.isAfter(lastInclusiveDay)) {
            if (event.spansDay(d, zone)) {
                byDay.getOrPut(d) { mutableListOf() }.add(event)
            }
            d = d.plusDays(1)
        }
    }
    return byDay.mapValues { (_, list) -> list.sortedWith(DeviceEventDrawOrder) }
}

/**
 * Unified timed timeline item: either a folded Persona to-do group or a local device calendar event.
 * Both participate in side-by-side lane placement when they overlap on the same day column.
 */
internal sealed interface TimedAxisItem {
    val key: String
    val startMinutes: Float
    val visualEndMinutes: Float
    val isTodo: Boolean

    data class TodoGroup(
        val group: AxisFoldedGroup,
        override val startMinutes: Float,
        override val visualEndMinutes: Float,
    ) : TimedAxisItem {
        override val key: String get() = "todo:${group.primary.todoId}"
        override val isTodo: Boolean get() = true
    }

    data class DeviceEvent(
        val event: DeviceCalendarEvent,
        override val startMinutes: Float,
        val trueEndMinutes: Float,
        override val visualEndMinutes: Float,
    ) : TimedAxisItem {
        override val key: String get() = "event:${event.id}"
        override val isTodo: Boolean get() = false
    }
}

/** A [TimedAxisItem] assigned to horizontal [lane] of [lanes] within its day column. */
internal data class PlacedTimedAxisItem(
    val item: TimedAxisItem,
    val lane: Int,
    val lanes: Int,
)

/**
 * Assigns side-by-side lanes for overlapping timed Persona to-dos and timed device events on [day].
 * When [timedEvents] is empty, every to-do keeps full width (`lane = 0, lanes = 1`).
 */
internal fun layoutTimelineDay(
    foldedTodos: List<AxisFoldedGroup>,
    timedEvents: List<DeviceCalendarEvent>,
    day: LocalDate,
    zone: ZoneId,
    todoSpanMinutes: Float,
    minEventSpanMinutes: Float = DeviceEventMinSpanMinutes,
): List<PlacedTimedAxisItem> {
    if (foldedTodos.isEmpty() && timedEvents.isEmpty()) return emptyList()
    val todoItems = foldedTodos.map { g ->
        val start = g.primary.minutes.coerceIn(0f, MinutesPerDay)
        val end = (start + todoSpanMinutes.coerceAtLeast(1f)).coerceAtMost(MinutesPerDay)
        TimedAxisItem.TodoGroup(g, startMinutes = start, visualEndMinutes = end)
    }
    if (timedEvents.isEmpty()) {
        return todoItems.map { PlacedTimedAxisItem(it, lane = 0, lanes = 1) }
    }
    val eventItems = timedEvents.map { e ->
        val (s, trueEnd) = e.clippedMinutesOnDay(day, zone)
        val visualEnd = maxOf(trueEnd, s + minEventSpanMinutes).coerceAtMost(MinutesPerDay)
        TimedAxisItem.DeviceEvent(e, startMinutes = s, trueEndMinutes = trueEnd, visualEndMinutes = visualEnd)
    }
    val sorted = (todoItems + eventItems).sortedWith(
        compareBy<TimedAxisItem>({ it.startMinutes }, { !it.isTodo }, { -it.visualEndMinutes }, { it.key }),
    )
    val result = mutableListOf<PlacedTimedAxisItem>()
    val cluster = mutableListOf<TimedAxisItem>()
    var clusterEnd = -1f

    fun flushCluster() {
        if (cluster.isEmpty()) return
        val laneEnds = mutableListOf<Float>()
        val assigned = mutableListOf<Pair<TimedAxisItem, Int>>()
        for (item in cluster) {
            var chosen = -1
            for (i in laneEnds.indices) {
                if (laneEnds[i] <= item.startMinutes) {
                    chosen = i
                    laneEnds[i] = item.visualEndMinutes
                    break
                }
            }
            if (chosen < 0) {
                chosen = laneEnds.size
                laneEnds += item.visualEndMinutes
            }
            assigned += item to chosen
        }
        val totalLanes = laneEnds.size.coerceAtLeast(1)
        for ((item, lane) in assigned) {
            result += PlacedTimedAxisItem(item = item, lane = lane, lanes = totalLanes)
        }
        cluster.clear()
    }

    for (item in sorted) {
        if (cluster.isNotEmpty() && item.startMinutes >= clusterEnd) {
            flushCluster()
        }
        cluster += item
        clusterEnd = maxOf(clusterEnd, item.visualEndMinutes)
    }
    flushCluster()
    return result
}

/**
 * Pure read-only [DeviceCalendarEventSource] backed by Android's [CalendarContract.Instances].
 * Always executes queries on [ioDispatcher] (never the main thread) and returns empty silently when
 * `READ_CALENDAR` is not granted or a [SecurityException] / provider error occurs.
 */
internal class AndroidDeviceCalendarEventSource(
    context: Context,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val permissionCheck: () -> Boolean = { hasReadCalendarPermission(context) },
) : DeviceCalendarEventSource {
    private val appContext = context.applicationContext

    override suspend fun loadEvents(from: LocalDate, until: LocalDate, zone: ZoneId): List<DeviceCalendarEvent> {
        if (!until.isAfter(from)) return emptyList()
        if (!permissionCheck()) return emptyList()
        return withContext(ioDispatcher) {
            if (!permissionCheck()) return@withContext emptyList()
            // Pad query bounds by +/-1 day so all-day UTC midnight instances in any timezone (UTC-12..UTC+14)
            // are never clipped out before local-zone filtering.
            val queryStart = from.minusDays(1).atStartOfDay(zone).toInstant().toEpochMilli()
            val queryEnd = until.plusDays(1).atStartOfDay(zone).toInstant().toEpochMilli()
            val windowStart = from.atStartOfDay(zone).toInstant()
            val windowEnd = until.atStartOfDay(zone).toInstant()
            val uri = CalendarContract.Instances.CONTENT_URI.buildUpon().also {
                ContentUris.appendId(it, queryStart)
                ContentUris.appendId(it, queryEnd)
            }.build()
            val seen = linkedMapOf<String, DeviceCalendarEvent>()
            try {
                appContext.contentResolver.query(
                    uri,
                    INSTANCE_PROJECTION,
                    null,
                    null,
                    "${CalendarContract.Instances.BEGIN} ASC, ${CalendarContract.Instances.EVENT_ID} ASC",
                )?.use { cursor ->
                    while (cursor.moveToNext()) {
                        val eventId = cursor.getLong(COL_EVENT_ID)
                        val title = cursor.getString(COL_TITLE)
                        val begin = cursor.getLong(COL_BEGIN)
                        val end = cursor.getLong(COL_END)
                        val allDay = cursor.getInt(COL_ALL_DAY) != 0
                        val displayColor = if (cursor.isNull(COL_DISPLAY_COLOR)) null else cursor.getInt(COL_DISPLAY_COLOR)
                        val calendarColor = if (cursor.isNull(COL_CALENDAR_COLOR)) null else cursor.getInt(COL_CALENDAR_COLOR)
                        val calendarName = cursor.getString(COL_CALENDAR_NAME)
                        val location = cursor.getString(COL_LOCATION)
                        val visible = if (cursor.isNull(COL_VISIBLE)) null else cursor.getInt(COL_VISIBLE)
                        val status = if (cursor.isNull(COL_STATUS)) null else cursor.getInt(COL_STATUS)
                        val projected = projectCalendarInstance(
                            eventId = eventId,
                            title = title,
                            beginMillis = begin,
                            endMillis = end,
                            allDay = allDay,
                            displayColor = displayColor,
                            calendarColor = calendarColor,
                            calendarName = calendarName,
                            location = location,
                            visible = visible,
                            status = status,
                            zone = zone,
                        ) ?: continue
                        val effectiveEnd = if (projected.end.isAfter(projected.start)) projected.end else projected.start.plusSeconds(1)
                        if (projected.start.isBefore(windowEnd) && effectiveEnd.isAfter(windowStart)) {
                            seen.putIfAbsent(projected.id, projected)
                        }
                    }
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: SecurityException) {
                return@withContext emptyList()
            } catch (_: RuntimeException) {
                return@withContext emptyList()
            }
            seen.values.toList()
        }
    }

    internal companion object {
        private const val COL_EVENT_ID = 0
        private const val COL_TITLE = 1
        private const val COL_BEGIN = 2
        private const val COL_END = 3
        private const val COL_ALL_DAY = 4
        private const val COL_DISPLAY_COLOR = 5
        private const val COL_CALENDAR_COLOR = 6
        private const val COL_CALENDAR_NAME = 7
        private const val COL_LOCATION = 8
        private const val COL_VISIBLE = 9
        private const val COL_STATUS = 10

        val INSTANCE_PROJECTION = arrayOf(
            CalendarContract.Instances.EVENT_ID,
            CalendarContract.Instances.TITLE,
            CalendarContract.Instances.BEGIN,
            CalendarContract.Instances.END,
            CalendarContract.Instances.ALL_DAY,
            CalendarContract.Instances.DISPLAY_COLOR,
            CalendarContract.Instances.CALENDAR_COLOR,
            CalendarContract.Instances.CALENDAR_DISPLAY_NAME,
            CalendarContract.Instances.EVENT_LOCATION,
            CalendarContract.Instances.VISIBLE,
            CalendarContract.Instances.STATUS,
        )
    }
}

/**
 * Safely remembers a `READ_CALENDAR` permission requester, returning a no-op fallback if no
 * [LocalActivityResultRegistryOwner] is available (such as in Compose previews).
 */
@Composable
internal fun rememberReadCalendarPermissionRequester(onResult: (Boolean) -> Unit): () -> Unit {
    val owner = LocalActivityResultRegistryOwner.current
    if (owner == null) return { onResult(false) }
    val launcher = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission(), onResult)
    return { launcher.launch(Manifest.permission.READ_CALENDAR) }
}

/**
 * Toggles the opt-in local device calendar event overlay on [calendarState], requesting `READ_CALENDAR` on demand
 * and offering a Settings shortcut if permission is denied or permanently denied.
 */
@Composable
internal fun rememberDeviceEventsToggle(calendarState: TodoCalendarState): (Boolean) -> Unit {
    val context = LocalContext.current
    val feedback = LocalAppFeedback.current
    val injectedSource = LocalDeviceCalendarEventSource.current
    val deniedMessage = stringResource(R.string.agents_todo_calendar_event_permission_needed)
    val openSettingsLabel = stringResource(R.string.agents_todo_calendar_event_open_settings)
    val requestPermission = rememberReadCalendarPermissionRequester { granted ->
        if (granted) {
            calendarState.selectShowDeviceEvents(true)
        } else {
            calendarState.selectShowDeviceEvents(false)
            feedback?.notice(deniedMessage, FeedbackAction(openSettingsLabel) { openAppSystemSettings(context) })
        }
    }
    return { enable ->
        if (!enable) {
            calendarState.selectShowDeviceEvents(false)
        } else if (injectedSource != null || hasReadCalendarPermission(context)) {
            calendarState.selectShowDeviceEvents(true)
        } else {
            requestPermission()
        }
    }
}

/** Opens the phone's system Calendar app at [event], falling back to the event's start timestamp. */
internal fun openSystemCalendarForEvent(context: Context, event: DeviceCalendarEvent): Boolean {
    val flags = Intent.FLAG_ACTIVITY_NEW_TASK
    val eventIntent = Intent(Intent.ACTION_VIEW).apply {
        data = ContentUris.withAppendedId(CalendarContract.Events.CONTENT_URI, event.eventId)
        putExtra(CalendarContract.EXTRA_EVENT_BEGIN_TIME, event.start.toEpochMilli())
        putExtra(CalendarContract.EXTRA_EVENT_END_TIME, event.end.toEpochMilli())
        addFlags(flags)
    }
    try {
        context.startActivity(eventIntent)
        return true
    } catch (_: ActivityNotFoundException) {
        // Fall through to time-based calendar URI.
    } catch (_: SecurityException) {
        // Fall through to time-based calendar URI.
    }
    val timeUri = CalendarContract.CONTENT_URI.buildUpon()
        .appendPath("time")
        .appendPath(event.start.toEpochMilli().toString())
        .build()
    return try {
        context.startActivity(Intent(Intent.ACTION_VIEW, timeUri).addFlags(flags))
        true
    } catch (_: ActivityNotFoundException) {
        false
    } catch (_: SecurityException) {
        false
    }
}

/** Opens Android's App Info settings page for this app so permanently denied permissions can be enabled. */
internal fun openAppSystemSettings(context: Context): Boolean {
    val intent = Intent(
        Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
        Uri.fromParts("package", context.packageName, null),
    ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    return try {
        context.startActivity(intent)
        true
    } catch (_: ActivityNotFoundException) {
        false
    } catch (_: SecurityException) {
        false
    }
}

/** Human-readable time range for a timed event on a given day, e.g. `"09:00 – 09:30"`. */
internal fun formatDeviceEventTimeRange(
    event: DeviceCalendarEvent,
    locale: Locale,
    zone: ZoneId,
    allDayLabel: String,
): String {
    if (event.allDay) return allDayLabel
    val timeFmt = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale)
    val startZ = event.start.atZone(zone)
    val endZ = event.end.atZone(zone)
    val startText = timeFmt.format(startZ)
    if (!event.end.isAfter(event.start)) return startText
    val endText = timeFmt.format(endZ)
    return "$startText – $endText"
}

/** Human-readable full date and time span for [DeviceCalendarEventSheet]. */
internal fun formatDeviceEventWhen(
    event: DeviceCalendarEvent,
    locale: Locale,
    zone: ZoneId,
    allDayLabel: String,
): String {
    val dayFmt = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMdEEE"), locale)
    val shortDayFmt = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMdEEE"), locale)
    val timeFmt = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale)
    val startZ = event.start.atZone(zone)
    val effectiveEnd = if (event.end.isAfter(event.start)) event.end else event.start
    if (event.allDay) {
        val startDate = startZ.toLocalDate()
        val lastDate = effectiveEnd.minusSeconds(1).atZone(zone).toLocalDate()
            .let { if (it.isBefore(startDate)) startDate else it }
        return if (startDate == lastDate) {
            "${dayFmt.format(startDate)} · $allDayLabel"
        } else {
            val second = if (lastDate.year == startDate.year) shortDayFmt.format(lastDate) else dayFmt.format(lastDate)
            "${dayFmt.format(startDate)} – $second · $allDayLabel"
        }
    }
    val endZ = effectiveEnd.atZone(zone)
    return if (startZ.toLocalDate() == endZ.toLocalDate()) {
        val range = if (event.end.isAfter(event.start)) "${timeFmt.format(startZ)} – ${timeFmt.format(endZ)}" else timeFmt.format(startZ)
        "${dayFmt.format(startZ.toLocalDate())} · $range"
    } else {
        "${shortDayFmt.format(startZ.toLocalDate())} ${timeFmt.format(startZ)} – ${shortDayFmt.format(endZ.toLocalDate())} ${timeFmt.format(endZ)}"
    }
}

/** Displays [event.title] or a localized fallback when the calendar event has no title. */
@Composable
internal fun deviceEventDisplayTitle(event: DeviceCalendarEvent): String =
    event.title.ifBlank { stringResource(R.string.agents_todo_calendar_event_untitled) }

/**
 * Leading calendar color bar for a read-only device event (matches iOS `CalendarEventMark`):
 * clearly distinguishes non-tickable calendar events from Persona to-dos' circular checkboxes.
 */
@Composable
internal fun DeviceCalendarEventMark(
    event: DeviceCalendarEvent,
    small: Boolean = false,
    modifier: Modifier = Modifier,
) {
    val color = event.resolvedColor(PersonaTheme.palette.accent)
    val width = if (small) CalendarTokens.edge else Tokens.Size.bar
    val height = if (small) Tokens.Size.dotL else Tokens.Size.iconXS
    Box(
        modifier
            .size(width = width, height = height)
            .clip(CircleShape)
            .background(color),
    )
}

/** Secondary read-only event line inside a Stacked Month cell: colored bar + muted single-line title. */
@Composable
internal fun MonthStackedDeviceEventLine(
    event: DeviceCalendarEvent,
    onOpen: (() -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val title = deviceEventDisplayTitle(event)
    val spoken = listOfNotNull(title, event.calendarName).joinToString(", ")
    Row(
        modifier
            .fillMaxWidth()
            .then(
                if (onOpen == null) Modifier
                else Modifier
                    .clip(RoundedCornerShape(CalendarTokens.chipRadius))
                    .clickable(onClick = onOpen)
                    .clearAndSetSemantics {
                        contentDescription = spoken
                        role = Role.Button
                        testTag = "todo-calendar-event-${event.id}"
                        onClick { onOpen(); true }
                    },
            ),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        DeviceCalendarEventMark(event = event, small = true)
        Text(
            text = title,
            style = PersonaTheme.type.micro,
            color = palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

/** Read-only all-day device calendar event chip in the Day / Multi-Day All-Day strip. */
@Composable
internal fun AllDayDeviceEventChip(
    event: DeviceCalendarEvent,
    onOpen: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val color = event.resolvedColor(palette.accent)
    val title = deviceEventDisplayTitle(event)
    val allDayLabel = stringResource(R.string.agents_todo_calendar_all_day)
    val spoken = listOfNotNull(title, allDayLabel, event.calendarName).joinToString(", ")
    val shape = RoundedCornerShape(CalendarTokens.chipRadius)
    Row(
        modifier
            .height(IntrinsicSize.Min)
            .clip(shape)
            .background(color.copy(alpha = DeviceEventFillAlpha))
            .border(Tokens.Size.hairline, color.copy(alpha = DeviceEventBorderAlpha), shape)
            .clickable(onClick = onOpen)
            .clearAndSetSemantics {
                contentDescription = spoken
                role = Role.Button
                testTag = "todo-calendar-event-${event.id}"
                onClick { onOpen(); true }
            },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.width(CalendarTokens.edge).fillMaxHeight().background(color))
        Text(
            text = title,
            style = PersonaTheme.type.micro,
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.padding(
                start = Tokens.Space.xs,
                end = Tokens.Space.xs,
                top = Tokens.Space.xxs,
                bottom = Tokens.Space.xxs,
            ),
        )
    }
}

/**
 * Timed device calendar event overlay block on the Day / Multi-Day / Week timeline axis.
 * Renders soft tinted fill + leading calendar color bar + title (+ time range when space allows).
 */
@Composable
internal fun AxisDeviceEventBlock(
    event: DeviceCalendarEvent,
    narrow: Boolean,
    showTime: Boolean,
    locale: Locale,
    zone: ZoneId,
    onOpen: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val color = event.resolvedColor(palette.accent)
    val title = deviceEventDisplayTitle(event)
    val allDayLabel = stringResource(R.string.agents_todo_calendar_all_day)
    val timeText = remember(event, locale, zone, allDayLabel) {
        formatDeviceEventTimeRange(event, locale, zone, allDayLabel)
    }
    val spoken = listOfNotNull(title, timeText, event.location, event.calendarName).joinToString(", ")
    val shape = RoundedCornerShape(Tokens.Radius.badge)
    Row(
        modifier
            .clip(shape)
            .background(color.copy(alpha = DeviceEventFillAlpha))
            .border(Tokens.Size.hairline, color.copy(alpha = DeviceEventBorderAlpha), shape)
            .clickable(onClick = onOpen)
            .clearAndSetSemantics {
                contentDescription = spoken
                role = Role.Button
                testTag = "todo-calendar-event-${event.id}"
                onClick { onOpen(); true }
            },
        verticalAlignment = Alignment.Top,
    ) {
        Box(
            Modifier
                .width(if (narrow) CalendarTokens.edge else Tokens.Size.bar)
                .fillMaxHeight()
                .background(color),
        )
        Column(
            Modifier
                .weight(1f)
                .fillMaxSize()
                .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.flush),
        ) {
            Text(
                text = title,
                style = (if (narrow) PersonaTheme.type.micro else PersonaTheme.type.labelSmall).copy(
                    fontWeight = FontWeight.Medium,
                ),
                color = palette.ink,
                maxLines = if (narrow) 1 else 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (showTime && !narrow) {
                Text(
                    text = timeText,
                    style = PersonaTheme.type.micro,
                    color = palette.ink2,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

/** Read-only device calendar event row inside Day Sheet and Month List panel (no tick or reschedule controls). */
@Composable
internal fun DeviceEventListRow(
    event: DeviceCalendarEvent,
    locale: Locale,
    zone: ZoneId,
    onOpen: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val title = deviceEventDisplayTitle(event)
    val allDayLabel = stringResource(R.string.agents_todo_calendar_all_day)
    val timeText = remember(event, locale, zone, allDayLabel) {
        formatDeviceEventTimeRange(event, locale, zone, allDayLabel)
    }
    val subtitle = remember(timeText, event.location) {
        listOfNotNull(timeText, event.location).joinToString(" · ")
    }
    val spoken = listOfNotNull(title, subtitle, event.calendarName).joinToString(", ")
    val badge = event.calendarName ?: stringResource(R.string.agents_todo_calendar_event_readonly_badge)

    Row(
        modifier
            .fillMaxWidth()
            .clickable(onClick = onOpen)
            .clearAndSetSemantics {
                contentDescription = spoken
                role = Role.Button
                testTag = "todo-calendar-list-event-${event.id}"
                onClick { onOpen(); true }
            }
            .padding(vertical = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(
            Modifier.size(Tokens.Space.Standard.xl),
            contentAlignment = Alignment.Center,
        ) {
            DeviceCalendarEventMark(event = event, small = false)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                text = title,
                style = PersonaTheme.type.body,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = subtitle,
                style = PersonaTheme.type.caption,
                color = palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        JTag(badge)
    }
}

/** Lightweight read-only detail sheet shown when tapping a local device calendar event (never exposes todo edit actions). */
@Composable
internal fun DeviceCalendarEventSheet(
    event: DeviceCalendarEvent,
    locale: Locale,
    zone: ZoneId,
    onDismiss: () -> Unit,
    onOpenInCalendar: (() -> Boolean)? = null,
) {
    val palette = PersonaTheme.palette
    val context = LocalContext.current
    val feedback = LocalAppFeedback.current
    val title = deviceEventDisplayTitle(event)
    val allDayLabel = stringResource(R.string.agents_todo_calendar_all_day)
    val openFailed = stringResource(R.string.agents_todo_calendar_event_open_failed)
    val whenText = remember(event, locale, zone, allDayLabel) {
        formatDeviceEventWhen(event, locale, zone, allDayLabel)
    }
    val color = event.resolvedColor(palette.accent)

    JSheet(
        onDismiss = onDismiss,
        title = stringResource(R.string.agents_todo_calendar_event_sheet_title),
        scrollable = true,
    ) {
        Column(
            Modifier
                .fillMaxWidth()
                .padding(bottom = Tokens.Space.l)
                .testTag("todo-calendar-event-sheet"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Column(
                Modifier.padding(horizontal = rowPadding),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                Text(
                    text = title,
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                    maxLines = 4,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.testTag("todo-calendar-event-sheet-title"),
                )
                Text(
                    text = whenText,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                    modifier = Modifier.testTag("todo-calendar-event-sheet-when"),
                )
            }
            event.location?.let { loc ->
                JRow(
                    title = stringResource(R.string.agents_todo_calendar_event_location),
                    value = loc,
                    modifier = Modifier.testTag("todo-calendar-event-sheet-location"),
                )
            }
            event.calendarName?.let { calName ->
                Row(
                    Modifier
                        .fillMaxWidth()
                        .padding(horizontal = rowPadding, vertical = Tokens.Space.s)
                        .testTag("todo-calendar-event-sheet-calendar"),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    Text(
                        text = stringResource(R.string.agents_todo_calendar_event_calendar),
                        style = PersonaTheme.type.body,
                        color = palette.ink,
                    )
                    Spacer(Modifier.weight(1f))
                    Box(Modifier.size(CalendarTokens.dot).clip(CircleShape).background(color))
                    Text(
                        text = calName,
                        style = PersonaTheme.type.callout,
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Text(
                text = stringResource(R.string.agents_todo_calendar_event_readonly_note),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
                modifier = Modifier.padding(horizontal = rowPadding),
            )
            JButton(
                text = stringResource(R.string.agents_todo_calendar_event_open_in_calendar),
                onClick = {
                    val opened = onOpenInCalendar?.invoke() ?: openSystemCalendarForEvent(context, event)
                    if (!opened) feedback?.notice(openFailed)
                },
                kind = JButtonKind.Secondary,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = rowPadding, vertical = Tokens.Space.xs)
                    .testTag("todo-calendar-event-open-system"),
            )
        }
    }
}
