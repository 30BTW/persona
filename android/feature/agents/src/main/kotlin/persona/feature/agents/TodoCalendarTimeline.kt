package persona.feature.agents

import android.text.format.DateFormat
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.calculateCentroid
import androidx.compose.foundation.gestures.calculateZoom
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoState
import persona.core.designsystem.CalendarTokens
import persona.core.designsystem.Haptic
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSheet
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberHaptics
import persona.core.designsystem.stableAlpha
import persona.core.domain.tasks.AxisFoldedGroup
import persona.core.domain.tasks.AxisTarget
import persona.core.domain.tasks.CalendarDaySheetOrder
import persona.core.domain.tasks.CalendarEntry
import persona.core.domain.tasks.DayFit
import persona.core.domain.tasks.NowLabelRoom
import persona.core.domain.tasks.axisColumn
import persona.core.domain.tasks.axisDropTarget
import persona.core.domain.tasks.axisTotalHeightDp
import persona.core.domain.tasks.clampBaseHourHeightDp
import persona.core.domain.tasks.dropOn
import persona.core.domain.tasks.edgeScroll
import persona.core.domain.tasks.firstHour
import persona.core.domain.tasks.fitDay
import persona.core.domain.tasks.foldOverlappingTimedEntries
import persona.core.domain.tasks.holdAddSlotTime
import persona.core.domain.tasks.minutes
import persona.core.domain.tasks.scaledHourHeightDp
import persona.core.domain.tasks.weekOf
import java.time.DayOfWeek
import java.time.Instant
import java.time.LocalDate
import java.time.LocalTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.TextStyle
import java.util.Locale
import kotlin.math.abs
import kotlin.math.roundToInt

private const val SingleDayAllDayCap = 4
private const val MultiDayAllDayCap = 2
private const val FaintNowAlpha = 0.35f

private sealed interface AllDayItem {
    val key: String
    data class TodoItem(val entry: CalendarEntry) : AllDayItem {
        override val key: String get() = "todo:${entry.todoId}"
    }
    data class EventItem(val event: DeviceCalendarEvent) : AllDayItem {
        override val key: String get() = "event:${event.id}"
    }
}

/**
 * The day / multi-day view's week strip (#19237): finger-following horizontal pager with system edge-back safety,
 * today in a red disc (or red text when another day is picked), weekend figures quieter, Simplified Chinese lunar
 * labels underneath each date, and colored open-todo dots.
 */
@Composable
internal fun TodoCalendarWeekStrip(
    anchor: LocalDate,
    firstDay: DayOfWeek,
    shownDays: List<LocalDate>,
    today: LocalDate,
    entries: Map<LocalDate, List<CalendarEntry>>,
    onPick: (LocalDate) -> Unit,
    onTurnWeek: (Int) -> Unit,
    modifier: Modifier = Modifier,
    deviceEvents: Map<LocalDate, List<DeviceCalendarEvent>> = emptyMap(),
) {
    val locale = LocalConfiguration.current.locales[0]
    val zone = ZoneId.systemDefault()
    val fontScale = LocalDensity.current.fontScale.coerceIn(1f, CalendarTokens.textScaleMaximum)
    val hasLunar = remember(locale) { TodoCalendarLunar.dayLabel(anchor, locale, zone) != null }
    val stripHeight = (CalendarTokens.stripMark * 1.9f + if (hasLunar) Tokens.Space.l else Tokens.Space.s) * fontScale

    TodoCalendarPager(
        enabled = true,
        onTurn = onTurnWeek,
        pageKey = weekOf(anchor, firstDay).first(),
        modifier = modifier.fillMaxWidth().height(stripHeight).testTag("todo-calendar-strip"),
    ) { weekOffset ->
        val weekDays = remember(anchor, firstDay, weekOffset) {
            weekOf(anchor.plusWeeks(weekOffset.toLong()), firstDay)
        }
        WeekStripPage(
            days = weekDays,
            shownDays = shownDays,
            today = today,
            entries = entries,
            deviceEvents = deviceEvents,
            locale = locale,
            zone = zone,
            onPick = onPick,
        )
    }
}

@Composable
private fun WeekStripPage(
    days: List<LocalDate>,
    shownDays: List<LocalDate>,
    today: LocalDate,
    entries: Map<LocalDate, List<CalendarEntry>>,
    deviceEvents: Map<LocalDate, List<DeviceCalendarEvent>>,
    locale: Locale,
    zone: ZoneId,
    onPick: (LocalDate) -> Unit,
) {
    val palette = PersonaTheme.palette
    val res = agentResources()
    val isMulti = shownDays.size > 1
    Row(
        Modifier
            .fillMaxSize()
            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (day in days) {
            val inShown = day in shownDays
            val open = entries[day].orEmpty().filter { !it.done }
            val lunar = remember(day, locale, zone) { TodoCalendarLunar.dayLabel(day, locale, zone) }
            val spoken = remember(day, open.size, locale, lunar) {
                val datePart = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMMdEEEE"), locale).format(day)
                val openPart = res.getQuantityString(R.plurals.agents_todo_calendar_open, open.size, open.size)
                listOfNotNull(datePart, lunar, openPart).joinToString(", ")
            }
            Column(
                Modifier
                    .weight(1f)
                    .clip(RoundedCornerShape(Tokens.Radius.control))
                    .then(if (isMulti && inShown) Modifier.background(palette.sunken) else Modifier)
                    .clickable { onPick(day) }
                    .clearAndSetSemantics {
                        contentDescription = spoken
                        selected = inShown
                        role = Role.Tab
                        testTag = "todo-calendar-strip-$day"
                        onClick { onPick(day); true }
                    }
                    .padding(vertical = Tokens.Space.xxs),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Text(
                    text = day.dayOfWeek.getDisplayName(TextStyle.NARROW, locale),
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                )
                CalendarDayFigure(
                    day = day,
                    today = day == today,
                    picked = inShown && !isMulti,
                    lunar = lunar,
                )
                CalendarEntryDots(entries = open, deviceEvents = deviceEvents[day].orEmpty())
            }
        }
    }
}

/**
 * Time axis for Single Day, phone Multi-Day (2 days), or tablet Week (7 days) (#19237):
 * - Half-hour height single-line timed to-dos (tick circle, title, trailing overdue or actionable state),
 *   overlapping items automatically folded into "and N more" with a sheet to expand/tick/open.
 * - All Day row with two-column layout on Single Day, folding overflow into "N more" / "Show less".
 * - Hold on an empty slot (tap adds nothing!) shows a finger-following 15-minute snapped "New To-Do" preview line
 *   and opens Quick Add on release; long-press drag on an existing to-do reschedules it with Undo.
 * - Two-finger pinch zooms hour height (40–150 dp/h, persisted per device) while scaling smoothly with fontScale.
 * - Full bottom room below 24:00 so a 23:59 entry scrolls completely into view and stays clickable without overscroll.
 */
@Composable
internal fun TodoCalendarTimeline(
    days: List<LocalDate>,
    entries: Map<LocalDate, List<CalendarEntry>>,
    narrow: Boolean,
    showsDayHeader: Boolean,
    today: LocalDate,
    now: Instant,
    baseHourHeightDp: Float,
    onBaseHourHeightChange: (Float) -> Unit,
    onOpen: (String) -> Unit,
    onPickDay: (LocalDate) -> Unit,
    modifier: Modifier = Modifier,
    deviceEvents: Map<LocalDate, List<DeviceCalendarEvent>> = emptyMap(),
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit = {},
    onToggleDone: ((String, Boolean) -> Unit)? = null,
    onAdd: ((CalendarSlot) -> Unit)? = null,
    onMove: ((String, TodoDue) -> Unit)? = null,
    onReschedule: ((String) -> Unit)? = null,
    onHoldPage: ((Boolean) -> Unit)? = null,
    refocus: Int = 0,
    sharedScrollMinutes: Float? = null,
    isCurrentPage: Boolean = true,
    onScrollMinutesChange: ((Float) -> Unit)? = null,
) {
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    val palette = PersonaTheme.palette
    val density = LocalDensity.current
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val haptics = rememberHaptics()
    val scope = rememberCoroutineScope()
    val fontScale = density.fontScale.coerceIn(1f, CalendarTokens.textScaleMaximum)

    var liveBaseHourDp by remember(baseHourHeightDp) { mutableFloatStateOf(clampBaseHourHeightDp(baseHourHeightDp)) }
    var pinching by remember { mutableStateOf(false) }
    val hourHeightDp = scaledHourHeightDp(liveBaseHourDp, fontScale)
    val hourDp = Tokens.Size.line * hourHeightDp
    val minLineDp = Tokens.Size.wellXS * fontScale
    val lineHeightDp = maxOf(hourHeightDp * 0.5f, minLineDp.value)
    val lineDp = Tokens.Size.line * lineHeightDp
    val totalHeightDp = axisTotalHeightDp(hourHeightDp, lineHeightDp)
    val totalAxisDp = Tokens.Size.line * totalHeightDp
    val hourPx = with(density) { hourDp.toPx() }
    val gutter = (if (narrow) CalendarTokens.gutterNarrow else CalendarTokens.gutter) * fontScale

    val allDay = remember(days, entries) { days.associateWith { d -> entries[d].orEmpty().filter { it.allDay } } }
    val allDayEvents = remember(days, deviceEvents) { days.associateWith { d -> deviceEvents[d].orEmpty().filter { it.allDay } } }
    val timed = remember(days, entries) { days.associateWith { d -> entries[d].orEmpty().filter { !it.allDay } } }
    val timedEvents = remember(days, deviceEvents) { days.associateWith { d -> deviceEvents[d].orEmpty().filter { !it.allDay } } }
    val overlapMinutes = (lineHeightDp / hourHeightDp) * 60f
    val folded = remember(timed, overlapMinutes) {
        timed.mapValues { (_, dayEntries) -> foldOverlappingTimedEntries(dayEntries, overlapMinutes) }
    }
    val placedByDay = remember(days, folded, timedEvents, overlapMinutes, zone) {
        days.associateWith { d ->
            layoutTimelineDay(
                foldedTodos = folded[d].orEmpty(),
                timedEvents = timedEvents[d].orEmpty(),
                day = d,
                zone = zone,
                todoSpanMinutes = overlapMinutes,
            )
        }
    }
    val nowHere = now.atZone(zone)
    val nowMinutes = if (nowHere.toLocalDate() == today && today in days) {
        nowHere.toLocalTime().toSecondOfDay() / 60f
    } else null

    val scroll = rememberScrollState()
    var allDayExpanded by remember(days.firstOrNull()) { mutableStateOf(false) }
    var overlapSheet by remember { mutableStateOf<Pair<LocalDate, Set<String>>?>(null) }

    val anyTimed = timed.values.any { it.isNotEmpty() } || timedEvents.values.any { it.isNotEmpty() }
    fun initialScrollHour(): Int {
        val todoList = timed.values.flatten()
        if (today in days || todoList.isNotEmpty()) return firstHour(days, todoList, now, zone)
        val earliestEventMin = days.flatMap { d ->
            timedEvents[d].orEmpty().map { it.clippedMinutesOnDay(d, zone).first }
        }.minOrNull()
        return if (earliestEventMin != null) ((earliestEventMin / 60f).toInt() - 1).coerceAtLeast(0)
        else firstHour(days, todoList, now, zone)
    }
    var aimedAtTodos by remember { mutableStateOf(false) }
    LaunchedEffect(anyTimed) {
        if (aimedAtTodos) return@LaunchedEffect
        aimedAtTodos = anyTimed
        val targetY = if (sharedScrollMinutes != null) {
            (sharedScrollMinutes / 60f * hourPx).roundToInt().coerceAtLeast(0)
        } else {
            ((initialScrollHour() - 0.25f) * hourPx).roundToInt().coerceAtLeast(0)
        }
        scroll.scrollTo(targetY)
    }
    LaunchedEffect(sharedScrollMinutes, isCurrentPage) {
        if (!isCurrentPage && sharedScrollMinutes != null) {
            val targetY = (sharedScrollMinutes / 60f * hourPx).roundToInt().coerceAtLeast(0)
            if (abs(scroll.value - targetY) > 2) scroll.scrollTo(targetY)
        }
    }
    LaunchedEffect(refocus) {
        if (refocus > 0 && isCurrentPage) {
            val targetY = ((initialScrollHour() - 0.25f) * hourPx).roundToInt().coerceAtLeast(0)
            scroll.animateScrollTo(targetY)
        }
    }
    val currentOnScrollMinutes by rememberUpdatedState(onScrollMinutesChange)
    LaunchedEffect(scroll, hourPx, isCurrentPage) {
        if (!isCurrentPage || hourPx <= 0f) return@LaunchedEffect
        snapshotFlow { scroll.value to scroll.isScrollInProgress }.collect { (y, draggingScroll) ->
            if (draggingScroll) currentOnScrollMinutes?.invoke(y / hourPx * 60f)
        }
    }

    var drag by remember { mutableStateOf<CalendarDrag?>(null) }
    var makingFinger by remember { mutableStateOf<Offset?>(null) }
    val viewport = remember { Placed() }
    val axisArea = remember { Placed() }
    val scrollBox = remember { Placed() }

    val targetOf = { d: CalendarDrag ->
        val page = viewport.coordinates
        val axis = axisArea.coordinates
        val box = scrollBox.coordinates
        if (page == null || axis == null || box == null || !page.isAttached || !axis.isAttached || !box.isAttached || d.finger.y < 0f) null
        else {
            val boxTop = page.localPositionOf(box, Offset.Zero).y
            val left = page.localPositionOf(axis, Offset.Zero).x
            axisDropTarget(
                x = d.finger.x - left,
                width = axis.size.width.toFloat(),
                days = days,
                rtl = rtl,
                onAllDay = d.finger.y < boxTop,
                blockTop = d.finger.y - boxTop + scroll.value - d.grab.y,
                hourHeight = hourPx,
            )
        }
    }
    val makingSlotOf = { finger: Offset ->
        val page = viewport.coordinates
        val axis = axisArea.coordinates
        val box = scrollBox.coordinates
        if (page == null || axis == null || box == null || !page.isAttached || !axis.isAttached || !box.isAttached || finger.y < 0f) null
        else {
            val boxTop = page.localPositionOf(box, Offset.Zero).y
            val left = page.localPositionOf(axis, Offset.Zero).x
            val colIdx = axisColumn(finger.x - left, axis.size.width.toFloat(), days.size, rtl)
            val day = colIdx?.let(days::getOrNull)
            if (day == null) null
            else if (finger.y < boxTop) CalendarSlot(day, null)
            else {
                val mins = (finger.y - boxTop + scroll.value) / hourPx * 60f
                CalendarSlot(day, holdAddSlotTime(mins))
            }
        }
    }

    val target by remember(drag, days, rtl, hourPx) { derivedStateOf { drag?.let(targetOf) } }
    val makingSlot by remember(makingFinger, days, rtl, hourPx) { derivedStateOf { makingFinger?.let(makingSlotOf) } }

    LaunchedEffect(drag) {
        if (drag == null) return@LaunchedEffect
        snapshotFlow { target }.drop(1).collect { if (it != null) haptics(Haptic.Selection) }
    }
    LaunchedEffect(makingFinger != null) {
        if (makingFinger == null) return@LaunchedEffect
        snapshotFlow { makingSlot }.drop(1).collect { if (it != null) haptics(Haptic.Selection) }
    }
    val activeEdgeFinger = drag?.finger ?: makingFinger
    LaunchedEffect(drag != null || makingFinger != null) {
        if (drag == null && makingFinger == null) return@LaunchedEffect
        val edge = with(density) { CalendarTokens.dragEdge.toPx() }
        val by = with(density) { CalendarTokens.dragScroll.toPx() }
        snapshotFlow {
            val finger = drag?.finger ?: makingFinger
            val page = viewport.coordinates
            val box = scrollBox.coordinates
            if (finger == null || page == null || box == null || !page.isAttached || !box.isAttached) 0
            else {
                val y = finger.y - page.localPositionOf(box, Offset.Zero).y
                if (y < 0f) 0 else edgeScroll(y, box.size.height.toFloat(), edge)
            }
        }.collectLatest { way ->
            while (way != 0) {
                withFrameNanos { }
                if (scroll.scrollBy(way * by) == 0f) break
            }
        }
    }

    val currentOnBaseHourChange by rememberUpdatedState(onBaseHourHeightChange)
    val currentOnHoldPage by rememberUpdatedState(onHoldPage)
    val currentOnAdd by rememberUpdatedState(onAdd)

    val moves = onMove?.let { move ->
        EntryMoves(
            lift = { entry, chip, at ->
                viewport.coordinates?.takeIf { it.isAttached && chip.isAttached }?.let { page ->
                    makingFinger = null
                    drag = CalendarDrag(entry, at, chip.size, page.localPositionOf(chip, at))
                    currentOnHoldPage?.invoke(true)
                    haptics(Haptic.Tap)
                }
            },
            carry = { chip, at ->
                val d = drag
                val page = viewport.coordinates
                if (d != null && page != null && page.isAttached && chip.isAttached) {
                    d.finger = page.localPositionOf(chip, at)
                }
            },
            drop = {
                val d = drag
                drag = null
                currentOnHoldPage?.invoke(false)
                val landing = d?.let(targetOf)
                if (d != null && landing != null) move(d.entry.todoId, d.entry.dropOn(landing, zone))
            },
            cancel = { id ->
                if (drag != null && (id == null || drag?.entry?.todoId == id)) {
                    drag = null
                    currentOnHoldPage?.invoke(false)
                }
            },
        )
    }
    val lifted = drag?.entry?.todoId
    val gutterAccentTime = (target as? AxisTarget.At)?.time ?: makingSlot?.time

    DisposableEffect(Unit) {
        onDispose {
            pinching = false
            drag = null
            makingFinger = null
            currentOnHoldPage?.invoke(false)
        }
    }

    Box(modifier.fillMaxSize().onGloballyPositioned { viewport.coordinates = it }) {
        Column(Modifier.fillMaxSize()) {
            if (showsDayHeader) DayHeader(days, today, narrow, gutter, locale, zone, onPickDay)
            AllDayRow(
                days = days,
                allDay = allDay,
                allDayEvents = allDayEvents,
                narrow = narrow,
                gutter = gutter,
                expanded = allDayExpanded,
                onToggleExpanded = { allDayExpanded = !allDayExpanded },
                target = target as? AxisTarget.AllDay,
                makingDay = makingSlot?.takeIf { it.time == null }?.day,
                lifted = lifted,
                moves = moves,
                onOpen = onOpen,
                onOpenDeviceEvent = onOpenDeviceEvent,
                onToggleDone = onToggleDone,
                onReschedule = onReschedule,
                onHoldStart = onAdd?.let {
                    { coords, at ->
                        if (drag == null) {
                            viewport.coordinates?.takeIf { it.isAttached && coords.isAttached }?.let { page ->
                                makingFinger = page.localPositionOf(coords, at)
                                onHoldPage?.invoke(true)
                                haptics(Haptic.Tap)
                            }
                        }
                    }
                },
                onHoldMove = { coords, at ->
                    val page = viewport.coordinates
                    if (makingFinger != null && page != null && page.isAttached && coords.isAttached) {
                        makingFinger = page.localPositionOf(coords, at)
                    }
                },
                onHoldEnd = {
                    val slot = makingFinger?.let(makingSlotOf)
                    if (makingFinger != null) {
                        makingFinger = null
                        currentOnHoldPage?.invoke(false)
                    }
                    if (slot != null) currentOnAdd?.invoke(slot)
                },
                onHoldCancel = {
                    if (makingFinger != null) {
                        makingFinger = null
                        currentOnHoldPage?.invoke(false)
                    }
                },
            )
            Box(Modifier.fillMaxWidth().height(Tokens.Size.line).background(palette.line))
            Box(
                Modifier
                    .weight(1f)
                    .fillMaxWidth()
                    .onGloballyPositioned { scrollBox.coordinates = it }
                    .pointerInput(fontScale) {
                        // Two-finger pinch-to-zoom on hour height (40–150 dp/h), keeping centroid time anchored.
                        awaitEachGesture {
                            awaitFirstDown(requireUnconsumed = false)
                            var pinchActive = false
                            var anchorMinutes = 0f
                            var anchorY = 0f
                            try {
                                while (true) {
                                    val event = awaitPointerEvent()
                                    val pressed = event.changes.count { it.pressed }
                                    if (pressed == 0) break
                                    if (pressed >= 2) {
                                        val zoom = event.calculateZoom()
                                        val centroid = event.calculateCentroid(useCurrent = true)
                                        if (!pinchActive) {
                                            pinchActive = true
                                            pinching = true
                                            currentOnHoldPage?.invoke(true)
                                            val curHourPx = with(density) { (Tokens.Size.line * scaledHourHeightDp(liveBaseHourDp, fontScale)).toPx() }
                                            anchorY = centroid.y
                                            anchorMinutes = ((scroll.value + anchorY) / curHourPx * 60f).coerceIn(0f, 24f * 60f)
                                        }
                                        if (zoom.isFinite() && zoom > 0f && abs(zoom - 1f) > 0.002f) {
                                            liveBaseHourDp = clampBaseHourHeightDp(liveBaseHourDp * zoom)
                                            val nextHourPx = with(density) { (Tokens.Size.line * scaledHourHeightDp(liveBaseHourDp, fontScale)).toPx() }
                                            val nextScroll = (anchorMinutes / 60f * nextHourPx - anchorY).roundToInt().coerceAtLeast(0)
                                            scope.launch { scroll.scrollTo(nextScroll) }
                                        }
                                        event.changes.forEach { it.consume() }
                                    } else if (pinchActive) {
                                        break
                                    }
                                }
                            } finally {
                                if (pinchActive) {
                                    pinching = false
                                    currentOnHoldPage?.invoke(false)
                                    currentOnBaseHourChange(liveBaseHourDp)
                                }
                            }
                        }
                    }
                    .verticalScroll(scroll, enabled = !pinching),
            ) {
                TimelineAxisGrid(
                    days = days,
                    today = today,
                    locale = locale,
                    zone = zone,
                    narrow = narrow,
                    gutter = gutter,
                    hourDp = hourDp,
                    hourPx = hourPx,
                    lineDp = lineDp,
                    totalAxisDp = totalAxisDp,
                    nowMinutes = nowMinutes,
                    gutterAccentTime = gutterAccentTime,
                    placedByDay = placedByDay,
                    targetAt = target as? AxisTarget.At,
                    makingSlot = makingSlot,
                    lifted = lifted,
                    moves = moves,
                    viewport = viewport,
                    axisArea = axisArea,
                    canAdd = onAdd != null,
                    onMakingStart = { finger ->
                        makingFinger = finger
                        currentOnHoldPage?.invoke(true)
                        haptics(Haptic.Tap)
                    },
                    onMakingMove = { finger -> makingFinger = finger },
                    onMakingEnd = {
                        val slot = makingFinger?.let(makingSlotOf)
                        if (makingFinger != null) {
                            makingFinger = null
                            currentOnHoldPage?.invoke(false)
                        }
                        if (slot != null) currentOnAdd?.invoke(slot)
                    },
                    onMakingCancel = {
                        if (makingFinger != null) {
                            makingFinger = null
                            currentOnHoldPage?.invoke(false)
                        }
                    },
                    onQuickAddAction = { slot -> currentOnAdd?.invoke(slot) },
                    onToggleDone = onToggleDone,
                    onOpen = onOpen,
                    onOpenDeviceEvent = onOpenDeviceEvent,
                    onExpandOverlap = { day, groupEntries ->
                        overlapSheet = day to groupEntries.mapTo(linkedSetOf()) { it.todoId }
                    },
                    onReschedule = onReschedule,
                )
            }
        }
        drag?.let { d -> CalendarDragGhost(d, target?.let { dueWords(d.entry.dropOn(it, zone), locale, zone, now) }) }
    }

    overlapSheet?.let { (day, ids) ->
        val liveEntries = entries[day].orEmpty().filter { it.todoId in ids }
        if (liveEntries.isEmpty()) {
            LaunchedEffect(day, ids) { overlapSheet = null }
        } else {
            TodoCalendarOverlapSheet(
                day = day,
                entries = liveEntries,
                locale = locale,
                onDismiss = { overlapSheet = null },
                onOpen = { id ->
                    overlapSheet = null
                    onOpen(id)
                },
                onToggleDone = onToggleDone,
                onReschedule = onReschedule?.let { r -> { id -> overlapSheet = null; r(id) } },
            )
        }
    }
}

@Composable
private fun TimelineAxisGrid(
    days: List<LocalDate>,
    today: LocalDate,
    locale: Locale,
    zone: ZoneId,
    narrow: Boolean,
    gutter: Dp,
    hourDp: Dp,
    hourPx: Float,
    lineDp: Dp,
    totalAxisDp: Dp,
    nowMinutes: Float?,
    gutterAccentTime: LocalTime?,
    placedByDay: Map<LocalDate, List<PlacedTimedAxisItem>>,
    targetAt: AxisTarget.At?,
    makingSlot: CalendarSlot?,
    lifted: String?,
    moves: EntryMoves?,
    viewport: Placed,
    axisArea: Placed,
    canAdd: Boolean,
    onMakingStart: (Offset) -> Unit,
    onMakingMove: (Offset) -> Unit,
    onMakingEnd: () -> Unit,
    onMakingCancel: () -> Unit,
    onQuickAddAction: (CalendarSlot) -> Unit,
    onToggleDone: ((String, Boolean) -> Unit)?,
    onOpen: (String) -> Unit,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit,
    onExpandOverlap: (LocalDate, List<CalendarEntry>) -> Unit,
    onReschedule: ((String) -> Unit)?,
) {
    val palette = PersonaTheme.palette
    val currentMakingStart by rememberUpdatedState(onMakingStart)
    val currentMakingMove by rememberUpdatedState(onMakingMove)
    val currentMakingEnd by rememberUpdatedState(onMakingEnd)
    val currentMakingCancel by rememberUpdatedState(onMakingCancel)
    val currentQuickAdd by rememberUpdatedState(onQuickAddAction)

    Row(Modifier.fillMaxWidth().height(totalAxisDp)) {
        HourGutter(
            width = gutter,
            hourDp = hourDp,
            narrow = narrow,
            locale = locale,
            nowMinutes = nowMinutes,
            accentTime = gutterAccentTime,
        )
        BoxWithConstraints(
            Modifier
                .weight(1f)
                .fillMaxHeight()
                .onGloballyPositioned { axisArea.coordinates = it }
                .testTag("todo-calendar-axis"),
        ) {
            val line = palette.line
            val columns = days.size
            Box(
                Modifier.fillMaxSize().drawBehind {
                    for (h in 1..24) {
                        drawLine(line, Offset(0f, h * hourPx), Offset(size.width, h * hourPx), Stroke.HairlineWidth)
                    }
                    for (i in 1 until columns) {
                        val x = i * size.width / columns
                        drawLine(line, Offset(x, 0f), Offset(x, size.height), Stroke.HairlineWidth)
                    }
                },
            )
            val column = maxWidth / columns
            val inset = Tokens.Space.xxs
            if (canAdd) {
                val res = agentResources()
                for ((i, day) in days.withIndex()) {
                    val colPlaced = remember(day) { Placed() }
                    val morningLabel = remember(locale) {
                        DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale)
                            .format(LocalTime.of(9, 0))
                    }
                    val addActionLabel = res.getString(R.string.agents_todo_calendar_add_at_hour, morningLabel)
                    Box(
                        Modifier
                            .offset(x = column * i)
                            .width(column)
                            .fillMaxHeight()
                            .onGloballyPositioned { colPlaced.coordinates = it }
                            .pointerInput(day) {
                                // Hold empty time slot to create; a plain tap adds nothing (#19237).
                                var startedHere = false
                                try {
                                    detectDragGesturesAfterLongPress(
                                        onDragStart = { at ->
                                            val page = viewport.coordinates
                                            val col = colPlaced.coordinates
                                            if (page != null && col != null && page.isAttached && col.isAttached) {
                                                startedHere = true
                                                currentMakingStart(page.localPositionOf(col, at))
                                            }
                                        },
                                        onDrag = { change, _ ->
                                            change.consume()
                                            val page = viewport.coordinates
                                            val col = colPlaced.coordinates
                                            if (page != null && col != null && page.isAttached && col.isAttached) {
                                                currentMakingMove(page.localPositionOf(col, change.position))
                                            }
                                        },
                                        onDragEnd = {
                                            startedHere = false
                                            currentMakingEnd()
                                        },
                                        onDragCancel = {
                                            startedHere = false
                                            currentMakingCancel()
                                        },
                                    )
                                } finally {
                                    if (startedHere) {
                                        startedHere = false
                                        currentMakingCancel()
                                    }
                                }
                            }
                            .clearAndSetSemantics {
                                testTag = "todo-calendar-axis-$day"
                                customActions = listOf(
                                    CustomAccessibilityAction(addActionLabel) {
                                        currentQuickAdd(CalendarSlot(day, LocalTime.of(9, 0)))
                                        true
                                    },
                                )
                            },
                    )
                }
            }
            targetAt?.let { t ->
                val i = days.indexOf(t.day)
                if (i >= 0) {
                    val ring = RoundedCornerShape(Tokens.Radius.badge)
                    Box(
                        Modifier
                            .offset(x = column * i + inset, y = hourDp * (t.time.toSecondOfDay() / 3600f))
                            .size(column - inset * 2, lineDp)
                            .background(palette.accentSoft, ring)
                            .border(CalendarTokens.dropRing, palette.accent, ring)
                            .testTag("todo-calendar-drop-at"),
                    )
                }
            }
            makingSlot?.takeIf { it.time != null }?.let { slot ->
                val i = days.indexOf(slot.day)
                if (i >= 0) {
                    NewTodoPreviewLine(
                        narrow = narrow,
                        modifier = Modifier
                            .offset(x = column * i + inset, y = hourDp * (slot.time!!.toSecondOfDay() / 3600f))
                            .size(column - inset * 2, lineDp),
                    )
                }
            }
            for ((i, day) in days.withIndex()) {
                val usableWidth = (column - inset * 2).coerceAtLeast(Tokens.Space.l)
                val dayItems = placedByDay[day].orEmpty()
                // Draw read-only device calendar event blocks underneath to-do rows, sharing horizontal lanes on overlap.
                for (placed in dayItems) {
                    val eventItem = placed.item as? TimedAxisItem.DeviceEvent ?: continue
                    key(eventItem.key) {
                        val laneGap = if (placed.lanes > 1) Tokens.Space.xxs else Tokens.Space.flush
                        val laneWidth = (usableWidth - laneGap * (placed.lanes - 1)) / placed.lanes
                        val blockHeight = maxOf(
                            hourDp * ((eventItem.trueEndMinutes - eventItem.startMinutes) / 60f),
                            lineDp,
                        )
                        val xOffset = column * i + inset + (laneWidth + laneGap) * placed.lane
                        val yOffset = hourDp * (eventItem.startMinutes / 60f)
                        AxisDeviceEventBlock(
                            event = eventItem.event,
                            narrow = narrow || placed.lanes > 2,
                            showTime = blockHeight >= lineDp * 1.45f && !narrow && placed.lanes <= 2,
                            locale = locale,
                            zone = zone,
                            onOpen = { onOpenDeviceEvent(eventItem.event) },
                            modifier = Modifier
                                .offset(x = xOffset, y = yOffset)
                                .size(laneWidth.coerceAtLeast(Tokens.Space.l), blockHeight),
                        )
                    }
                }
                for (placed in dayItems) {
                    val todoItem = placed.item as? TimedAxisItem.TodoGroup ?: continue
                    val group = todoItem.group
                    key(group.primary.todoId) {
                        val id = group.primary.todoId
                        val laneGap = if (placed.lanes > 1) Tokens.Space.xxs else Tokens.Space.flush
                        val laneWidth = (usableWidth - laneGap * (placed.lanes - 1)) / placed.lanes
                        val xOffset = column * i + inset + (laneWidth + laneGap) * placed.lane
                        AxisTimedLine(
                            group = group,
                            narrow = narrow || placed.lanes > 2,
                            compactMoreBadge = columns > 2 || placed.lanes > 1,
                            lifted = id == lifted,
                            moves = moves,
                            onToggleDone = onToggleDone?.let { toggle -> { toggle(id, !group.primary.done) } },
                            onOpen = { onOpen(id) },
                            onExpandOverlap = { onExpandOverlap(day, group.entries) },
                            onReschedule = onReschedule?.let { { it(id) } },
                            modifier = Modifier
                                .offset(x = xOffset, y = hourDp * (group.primary.minutes / 60f))
                                .size(laneWidth.coerceAtLeast(Tokens.Space.l), lineDp),
                        )
                    }
                }
            }
            if (nowMinutes != null) {
                val y = hourDp * (nowMinutes / 60f)
                if (days.size > 1) {
                    Box(
                        Modifier
                            .offset(y = y - Tokens.Size.lineMedium / 2)
                            .fillMaxWidth()
                            .height(Tokens.Size.lineMedium)
                            .stableAlpha(FaintNowAlpha)
                            .background(palette.danger.dot),
                    )
                }
                val i = days.indexOf(today)
                if (i >= 0) {
                    Box(
                        Modifier
                            .offset(x = column * i, y = y - Tokens.Size.lineMedium / 2)
                            .width(column)
                            .height(Tokens.Size.lineMedium)
                            .background(palette.danger.dot)
                            .testTag("todo-calendar-now"),
                    )
                    Box(
                        Modifier
                            .offset(x = column * i - CalendarTokens.nowDot / 2, y = y - CalendarTokens.nowDot / 2)
                            .size(CalendarTokens.nowDot)
                            .clip(CircleShape)
                            .background(palette.danger.dot),
                    )
                }
            }
        }
    }
}

@Composable
private fun DayHeader(
    days: List<LocalDate>,
    today: LocalDate,
    narrow: Boolean,
    gutter: Dp,
    locale: Locale,
    zone: ZoneId,
    onPick: (LocalDate) -> Unit,
) {
    val palette = PersonaTheme.palette
    Row(
        Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Spacer(Modifier.width(gutter))
        for (day in days) {
            val isToday = day == today
            val lunar = remember(day, locale, zone) { TodoCalendarLunar.dayLabel(day, locale, zone) }
            val spoken = remember(day, locale, lunar) {
                val datePart = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMMdEEEE"), locale).format(day)
                listOfNotNull(datePart, lunar).joinToString(", ")
            }
            val name = day.dayOfWeek.getDisplayName(if (narrow) TextStyle.NARROW else TextStyle.SHORT, locale)
            val cell = Modifier
                .weight(1f)
                .clip(RoundedCornerShape(Tokens.Radius.control))
                .clickable { onPick(day) }
                .clearAndSetSemantics {
                    contentDescription = spoken
                    role = Role.Button
                    testTag = "todo-calendar-day-header-$day"
                    onClick { onPick(day); true }
                }
                .padding(vertical = Tokens.Space.xxs)
            Column(cell, horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(name, style = PersonaTheme.type.micro, color = palette.ink3, maxLines = 1)
                CalendarDayFigure(day = day, today = isToday, picked = isToday, lunar = lunar)
            }
        }
    }
}

@Composable
private fun AllDayRow(
    days: List<LocalDate>,
    allDay: Map<LocalDate, List<CalendarEntry>>,
    allDayEvents: Map<LocalDate, List<DeviceCalendarEvent>>,
    narrow: Boolean,
    gutter: Dp,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    target: AxisTarget.AllDay?,
    makingDay: LocalDate?,
    lifted: String?,
    moves: EntryMoves?,
    onOpen: (String) -> Unit,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit,
    onToggleDone: ((String, Boolean) -> Unit)?,
    onReschedule: ((String) -> Unit)?,
    onHoldStart: ((androidx.compose.ui.layout.LayoutCoordinates, Offset) -> Unit)?,
    onHoldMove: (androidx.compose.ui.layout.LayoutCoordinates, Offset) -> Unit,
    onHoldEnd: () -> Unit,
    onHoldCancel: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val line = palette.line
    val isSingleDay = days.size == 1
    Row(Modifier.fillMaxWidth().height(IntrinsicSize.Min)) {
        Text(
            stringResource(R.string.agents_todo_calendar_all_day),
            style = PersonaTheme.type.micro,
            color = palette.ink3,
            maxLines = 2,
            textAlign = TextAlign.End,
            modifier = Modifier.width(gutter).padding(end = Tokens.Space.sm, top = Tokens.Space.xs, bottom = Tokens.Space.xs),
        )
        for (day in days) {
            val ring = RoundedCornerShape(CalendarTokens.chipRadius)
            val all: List<AllDayItem> = allDay[day].orEmpty().map { AllDayItem.TodoItem(it) } +
                allDayEvents[day].orEmpty().map { AllDayItem.EventItem(it) }
            val cap = if (isSingleDay) SingleDayAllDayCap else MultiDayAllDayCap
            val fit = if (expanded) DayFit(all, 0) else fitDay(all, cap)
            val cellPlaced = remember(day) { Placed() }
            val currentHoldStart by rememberUpdatedState(onHoldStart)
            val currentHoldMove by rememberUpdatedState(onHoldMove)
            val currentHoldEnd by rememberUpdatedState(onHoldEnd)
            val currentHoldCancel by rememberUpdatedState(onHoldCancel)
            val highlighted = target?.day == day || makingDay == day

            Column(
                Modifier
                    .weight(1f)
                    .fillMaxHeight()
                    .heightIn(min = CalendarTokens.allDayRow)
                    .onGloballyPositioned { cellPlaced.coordinates = it }
                    .drawBehind {
                        val x = if (layoutDirection == LayoutDirection.Rtl) size.width else 0f
                        drawLine(line, Offset(x, 0f), Offset(x, size.height), Stroke.HairlineWidth)
                    }
                    .then(
                        if (highlighted) Modifier.background(palette.accentSoft, ring).border(CalendarTokens.dropRing, palette.accent, ring)
                        else Modifier,
                    )
                    .then(
                        if (onHoldStart == null) Modifier
                        else Modifier.pointerInput(day) {
                            var startedHere = false
                            try {
                                detectDragGesturesAfterLongPress(
                                    onDragStart = { at ->
                                        cellPlaced.coordinates?.let {
                                            startedHere = true
                                            currentHoldStart?.invoke(it, at)
                                        }
                                    },
                                    onDrag = { change, _ ->
                                        change.consume()
                                        cellPlaced.coordinates?.let { currentHoldMove(it, change.position) }
                                    },
                                    onDragEnd = {
                                        startedHere = false
                                        currentHoldEnd()
                                    },
                                    onDragCancel = {
                                        startedHere = false
                                        currentHoldCancel()
                                    },
                                )
                            } finally {
                                if (startedHere) {
                                    startedHere = false
                                    currentHoldCancel()
                                }
                            }
                        },
                    )
                    .testTag("todo-calendar-allday-$day")
                    .padding(Tokens.Space.xxs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                if (makingDay == day) {
                    NewTodoPreviewLine(narrow = narrow, modifier = Modifier.fillMaxWidth().height(Tokens.Size.iconS))
                }
                if (isSingleDay && fit.shown.size >= 2) {
                    // Two-column All Day grid on Single Day (#19237).
                    val rows = fit.shown.chunked(2)
                    for (pair in rows) {
                        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                            for (item in pair) {
                                key(item.key) {
                                    when (item) {
                                        is AllDayItem.TodoItem -> AllDayEntryItem(
                                            entry = item.entry,
                                            lifted = item.entry.todoId == lifted,
                                            moves = moves,
                                            onToggleDone = onToggleDone?.let { t -> { t(item.entry.todoId, !item.entry.done) } },
                                            onOpen = { onOpen(item.entry.todoId) },
                                            onReschedule = onReschedule?.let { { it(item.entry.todoId) } },
                                            modifier = Modifier.weight(1f),
                                        )
                                        is AllDayItem.EventItem -> AllDayDeviceEventChip(
                                            event = item.event,
                                            onOpen = { onOpenDeviceEvent(item.event) },
                                            modifier = Modifier.weight(1f),
                                        )
                                    }
                                }
                            }
                            if (pair.size == 1) Spacer(Modifier.weight(1f))
                        }
                    }
                } else {
                    for (item in fit.shown) {
                        key(item.key) {
                            when (item) {
                                is AllDayItem.TodoItem -> AllDayEntryItem(
                                    entry = item.entry,
                                    lifted = item.entry.todoId == lifted,
                                    moves = moves,
                                    onToggleDone = if (isSingleDay) onToggleDone?.let { t -> { t(item.entry.todoId, !item.entry.done) } } else null,
                                    onOpen = { onOpen(item.entry.todoId) },
                                    onReschedule = onReschedule?.let { { it(item.entry.todoId) } },
                                    modifier = Modifier.fillMaxWidth(),
                                )
                                is AllDayItem.EventItem -> AllDayDeviceEventChip(
                                    event = item.event,
                                    onOpen = { onOpenDeviceEvent(item.event) },
                                    modifier = Modifier.fillMaxWidth(),
                                )
                            }
                        }
                    }
                }
                if (fit.more > 0) {
                    val overdueHidden = all.drop(fit.shown.size)
                        .any { it is AllDayItem.TodoItem && it.entry.overdue && !it.entry.done }
                    Text(
                        text = stringResource(R.string.agents_todo_calendar_n_more, fit.more),
                        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                        color = if (overdueHidden) palette.danger.text else palette.accent,
                        maxLines = 1,
                        modifier = Modifier
                            .clip(CircleShape)
                            .background(if (overdueHidden) palette.danger.tint else palette.accentSoft)
                            .clickable(onClick = onToggleExpanded)
                            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs)
                            .testTag("todo-calendar-allday-more-$day"),
                    )
                } else if (expanded && all.size > cap) {
                    Text(
                        text = stringResource(R.string.agents_todo_calendar_show_less),
                        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                        color = palette.accent,
                        maxLines = 1,
                        modifier = Modifier
                            .clickable(onClick = onToggleExpanded)
                            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs)
                            .testTag("todo-calendar-allday-less-$day"),
                    )
                }
            }
        }
    }
}

@Composable
private fun AllDayEntryItem(
    entry: CalendarEntry,
    lifted: Boolean,
    moves: EntryMoves?,
    onToggleDone: (() -> Unit)?,
    onOpen: () -> Unit,
    onReschedule: (() -> Unit)?,
    modifier: Modifier = Modifier,
) {
    if (onToggleDone == null) {
        EntryChip(
            entry = entry,
            modifier = modifier,
            lifted = lifted,
            moves = moves,
            onOpen = onOpen,
            onReschedule = onReschedule,
        )
        return
    }
    val palette = PersonaTheme.palette
    val placed = remember { Placed() }
    val current by rememberUpdatedState(entry)
    val handler by rememberUpdatedState(moves)
    val spoken = entrySpoken(entry)
    val changeDue = stringResource(R.string.agents_todo_calendar_change_due_action)
    val strike = if (entry.done) TextDecoration.LineThrough else null

    Row(
        modifier
            .height(IntrinsicSize.Min)
            .clip(RoundedCornerShape(CalendarTokens.chipRadius))
            .background(palette.sunken)
            .stableAlpha(
                when {
                    lifted -> CalendarTokens.liftedFade
                    entry.done -> CalendarTokens.doneFade
                    else -> 1f
                },
            ),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.width(CalendarTokens.edge).fillMaxHeight().background(palette.entryColors(entry).dot))
        CalendarTickButton(entry = entry, onToggle = onToggleDone, compact = true, modifier = Modifier.padding(start = Tokens.Space.xxs))
        Row(
            Modifier
                .weight(1f)
                .clickable(onClick = onOpen)
                .clearAndSetSemantics {
                    contentDescription = spoken
                    role = Role.Button
                    testTag = "todo-calendar-entry-${entry.todoId}"
                    onClick { onOpen(); true }
                    if (onReschedule != null) customActions = listOf(CustomAccessibilityAction(changeDue) { onReschedule(); true })
                }
                .then(
                    if (moves == null) Modifier
                    else Modifier
                        .onGloballyPositioned { placed.coordinates = it }
                        .pointerInput(entry.todoId) {
                            try {
                                detectDragGesturesAfterLongPress(
                                    onDragStart = { at -> placed.coordinates?.let { handler?.lift?.invoke(current, it, at) } },
                                    onDrag = { change, _ ->
                                        change.consume()
                                        placed.coordinates?.let { handler?.carry?.invoke(it, change.position) }
                                    },
                                    onDragEnd = { handler?.drop?.invoke() },
                                    onDragCancel = { handler?.cancel?.invoke(current.todoId) },
                                )
                            } finally {
                                handler?.cancel?.invoke(current.todoId)
                            }
                        },
                )
                .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = entry.title,
                style = PersonaTheme.type.micro.copy(textDecoration = strike),
                color = if (entry.done) palette.ink3 else if (entry.overdue) palette.danger.text else palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun HourGutter(
    width: Dp,
    hourDp: Dp,
    narrow: Boolean,
    locale: Locale,
    nowMinutes: Float?,
    accentTime: LocalTime?,
) {
    val palette = PersonaTheme.palette
    val hourFormat = remember(locale, narrow) {
        DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, if (narrow) "H" else "HHmm"), locale)
    }
    val clockFormat = remember(locale) {
        DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale)
    }
    val accentMinutes = accentTime?.let { it.toSecondOfDay() / 60f }
    val hours = (1..24).filter { h ->
        val m = h * 60f
        (nowMinutes == null || abs(m - nowMinutes) >= NowLabelRoom) &&
            (accentMinutes == null || abs(m - accentMinutes) >= NowLabelRoom)
    }
    val end = Tokens.Space.sm
    val nowPillMinutes = nowMinutes?.takeIf { accentMinutes == null || abs(it - accentMinutes) >= NowLabelRoom }

    Layout(
        content = {
            for (h in hours) {
                val label = if (h == 24) "24:00" else hourFormat.format(LocalTime.of(h, 0)) // i18n-ignore: 24-hour clock marker
                Text(label, style = PersonaTheme.type.micro, color = palette.ink3, maxLines = 1, softWrap = false)
            }
            if (nowPillMinutes != null) {
                Box(
                    Modifier
                        .clip(CircleShape)
                        .background(palette.danger.dot)
                        .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs)
                        .testTag("todo-calendar-now-label"),
                ) {
                    Text(
                        clockFormat.format(LocalTime.MIN.plusMinutes(nowPillMinutes.toLong())),
                        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Bold),
                        color = Tokens.Common.Light.onCountBadge,
                        maxLines = 1,
                        softWrap = false,
                    )
                }
            }
            if (accentTime != null) {
                Text(
                    clockFormat.format(accentTime),
                    style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Bold),
                    color = palette.accent,
                    maxLines = 1,
                    softWrap = false,
                    modifier = Modifier.testTag("todo-calendar-gutter-accent-time"),
                )
            }
        },
        modifier = Modifier.width(width).fillMaxHeight(),
    ) { measurables, constraints ->
        val loose = constraints.copy(minWidth = 0, minHeight = 0)
        val labels = measurables.map { it.measure(loose) }
        val w = constraints.maxWidth
        val hourPx = hourDp.toPx()
        layout(w, constraints.maxHeight) {
            var idx = 0
            for (h in hours) {
                val label = labels[idx++]
                val y = h * hourPx
                label.placeRelative((w - end.roundToPx() - label.width).coerceAtLeast(0), (y - label.height / 2f).roundToInt().coerceAtLeast(0))
            }
            if (nowPillMinutes != null) {
                val pill = labels[idx++]
                val y = nowPillMinutes / 60f * hourPx
                pill.placeRelative((w - Tokens.Space.xs.roundToPx() - pill.width).coerceAtLeast(0), (y - pill.height / 2f).roundToInt().coerceAtLeast(0))
            }
            if (accentMinutes != null) {
                val acc = labels[idx]
                val y = accentMinutes / 60f * hourPx
                acc.placeRelative((w - end.roundToPx() - acc.width).coerceAtLeast(0), (y - acc.height / 2f).roundToInt().coerceAtLeast(0))
            }
        }
    }
}

/** Finger-following "New To-Do" preview row shown during long-press hold on an empty slot (#19237). */
@Composable
private fun NewTodoPreviewLine(narrow: Boolean, modifier: Modifier = Modifier) {
    val palette = PersonaTheme.palette
    val shape = RoundedCornerShape(Tokens.Radius.badge)
    Row(
        modifier
            .clip(shape)
            .background(palette.accentSoft)
            .border(CalendarTokens.dropRing, palette.accent, shape)
            .padding(horizontal = Tokens.Space.xs)
            .testTag("todo-calendar-new-preview"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (!narrow) {
            Box(Modifier.size(Tokens.Size.markS).border(Tokens.Size.lineMedium, palette.accent, CircleShape))
        }
        Text(
            text = stringResource(R.string.agents_todo_calendar_new_todo_preview),
            style = PersonaTheme.type.labelSmall.copy(fontWeight = FontWeight.SemiBold),
            color = palette.accent,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Half-hour single-line timed to-do row on the axis (#19237):
 * tick circle (marks done/open with Undo), title, priority/reminder marks, trailing overdue or actionable state word,
 * and an interactive "and N more" pill whenever overlapping entries are folded into [group].
 */
@Composable
private fun AxisTimedLine(
    group: AxisFoldedGroup,
    narrow: Boolean,
    compactMoreBadge: Boolean,
    lifted: Boolean,
    moves: EntryMoves?,
    onToggleDone: (() -> Unit)?,
    onOpen: () -> Unit,
    onExpandOverlap: () -> Unit,
    onReschedule: (() -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val entry = group.primary
    val palette = PersonaTheme.palette
    val placed = remember { Placed() }
    val current by rememberUpdatedState(entry)
    val handler by rememberUpdatedState(moves)
    val spoken = entrySpoken(entry)
    val changeDue = stringResource(R.string.agents_todo_calendar_change_due_action)
    val colors = palette.entryColors(entry)
    val strike = if (entry.done) TextDecoration.LineThrough else null
    val trailingWord: Pair<String, androidx.compose.ui.graphics.Color>? = when {
        entry.done -> null
        entry.overdue -> stringResource(R.string.agents_todo_calendar_overdue) to palette.danger.text
        entry.state == TodoState.NeedsYou ||
            entry.state == TodoState.Working ||
            entry.state == TodoState.Unread ||
            entry.state == TodoState.FollowUp ->
            (entry.restStatus?.label ?: entry.state.label) to colors.text
        else -> null
    }

    Row(
        modifier
            .clip(RoundedCornerShape(Tokens.Radius.badge))
            .background(palette.sunken)
            .stableAlpha(
                when {
                    lifted -> CalendarTokens.liftedFade
                    entry.done -> CalendarTokens.doneFade
                    else -> 1f
                },
            ),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.width(Tokens.Size.bar).fillMaxHeight().background(colors.dot))
        if (onToggleDone != null && !narrow) {
            CalendarTickButton(
                entry = entry,
                onToggle = onToggleDone,
                compact = true,
                modifier = Modifier.padding(start = Tokens.Space.xxs),
            )
        }
        Row(
            Modifier
                .weight(1f)
                .fillMaxHeight()
                .clickable(onClick = onOpen)
                .clearAndSetSemantics {
                    contentDescription = spoken
                    role = Role.Button
                    testTag = "todo-calendar-entry-${entry.todoId}"
                    onClick { onOpen(); true }
                    if (onReschedule != null) customActions = listOf(CustomAccessibilityAction(changeDue) { onReschedule(); true })
                }
                .then(
                    if (moves == null) Modifier
                    else Modifier
                        .onGloballyPositioned { placed.coordinates = it }
                        .pointerInput(entry.todoId) {
                            try {
                                detectDragGesturesAfterLongPress(
                                    onDragStart = { at -> placed.coordinates?.let { handler?.lift?.invoke(current, it, at) } },
                                    onDrag = { change, _ ->
                                        change.consume()
                                        placed.coordinates?.let { handler?.carry?.invoke(it, change.position) }
                                    },
                                    onDragEnd = { handler?.drop?.invoke() },
                                    onDragCancel = { handler?.cancel?.invoke(current.todoId) },
                                )
                            } finally {
                                handler?.cancel?.invoke(current.todoId)
                            }
                        },
                )
                .padding(horizontal = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = entry.title,
                style = (if (narrow) PersonaTheme.type.micro else PersonaTheme.type.labelSmall).copy(textDecoration = strike),
                color = if (entry.done) palette.ink3 else palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (!narrow) {
                if (entry.high) JIcon(PersonaIcons.highPriority, null, size = Tokens.Size.markXS, tint = palette.cautionText)
                if (entry.reminding) JIcon(PersonaIcons.reminder, null, size = Tokens.Size.markXS, tint = palette.ink3)
                if (group.moreCount == 0 && trailingWord != null) {
                    Text(
                        text = trailingWord.first,
                        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                        color = trailingWord.second,
                        maxLines = 1,
                        softWrap = false,
                    )
                }
            }
        }
        if (group.moreCount > 0) {
            val badgeText = if (compactMoreBadge) {
                stringResource(R.string.agents_todo_calendar_more, group.moreCount)
            } else {
                stringResource(R.string.agents_todo_calendar_and_more, group.moreCount)
            }
            Text(
                text = badgeText,
                style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.SemiBold),
                color = if (group.hasOverdueHidden) palette.danger.text else palette.accent,
                maxLines = 1,
                softWrap = false,
                modifier = Modifier
                    .padding(end = Tokens.Space.xs)
                    .clip(CircleShape)
                    .background(if (group.hasOverdueHidden) palette.danger.tint else palette.accentSoft)
                    .clickable(onClick = onExpandOverlap)
                    .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xxs)
                    .testTag("todo-calendar-overlap-more-${entry.todoId}"),
            )
        }
    }
}

/** Sheet listing overlapping timed to-dos expanded from an "and N more" pill (#19237). */
@Composable
private fun TodoCalendarOverlapSheet(
    day: LocalDate,
    entries: List<CalendarEntry>,
    locale: Locale,
    onDismiss: () -> Unit,
    onOpen: (String) -> Unit,
    onToggleDone: ((String, Boolean) -> Unit)?,
    onReschedule: ((String) -> Unit)?,
) {
    val ordered = remember(entries) { entries.sortedWith(CalendarDaySheetOrder) }
    val title = stringResource(R.string.agents_todo_calendar_overlap_title)
    JSheet(onDismiss = onDismiss, title = title, scrollable = true) {
        Column(
            Modifier
                .fillMaxWidth()
                .padding(bottom = Tokens.Space.l)
                .testTag("todo-calendar-overlap-sheet"),
        ) {
            for (e in ordered) {
                CalendarDayListRow(
                    entry = e,
                    locale = locale,
                    onToggleDone = onToggleDone?.let { toggle -> { toggle(e.todoId, !e.done) } },
                    onReschedule = onReschedule?.let { r -> { r(e.todoId) } },
                    onOpen = { onOpen(e.todoId) },
                )
            }
        }
    }
}
