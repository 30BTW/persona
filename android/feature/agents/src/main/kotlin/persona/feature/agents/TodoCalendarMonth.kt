package persona.feature.agents

import android.text.format.DateFormat
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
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
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Rect
import androidx.compose.ui.graphics.TransformOrigin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.boundsInWindow
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.semantics.toggleableState
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import persona.core.contracts.TodoDue
import persona.core.designsystem.CalendarTokens
import persona.core.designsystem.Haptic
import persona.core.designsystem.JIcon
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rememberHaptics
import persona.core.designsystem.stableAlpha
import persona.core.domain.tasks.CalendarDaySheetOrder
import persona.core.domain.tasks.CalendarEntry
import persona.core.domain.tasks.CalendarMonthStyle
import persona.core.domain.tasks.dropOnDay
import persona.core.domain.tasks.edgeScroll
import persona.core.domain.tasks.fitDay
import persona.core.domain.tasks.isWeekend
import persona.core.domain.tasks.monthGrid
import persona.core.domain.tasks.monthWindow
import persona.core.domain.tasks.weekdays
import java.time.DayOfWeek
import java.time.Instant
import java.time.LocalDate
import java.time.YearMonth
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.TextStyle
import java.util.Locale

private const val MonthScrollRadius = 12
private const val StackedCompactFontScaleCutoff = 1.5f

private sealed interface MonthStackedItem {
    data class TodoItem(val entry: CalendarEntry) : MonthStackedItem
    data class EventItem(val event: DeviceCalendarEvent) : MonthStackedItem
}

/**
 * Vertically continuous scrolling Month view (#19237, iOS `TodoCalendarMonth.swift`).
 *
 * Months stack continuously under a fixed weekday header, each with its own title and only its own days.
 * Supports three persisted styles:
 * - [CalendarMonthStyle.Stacked]: tick ring + title per to-do, "+N" overflow pill, drag-to-reschedule across days.
 * - [CalendarMonthStyle.Compact]: compact week rows with colored dots for open to-dos.
 * - [CalendarMonthStyle.List]: compact dot months above a live list of the selected day's to-dos with tick + Undo.
 */
@Composable
internal fun TodoCalendarMonth(
    anchor: LocalDate,
    today: LocalDate,
    now: Instant,
    firstDay: DayOfWeek,
    style: CalendarMonthStyle,
    wide: Boolean,
    refocus: Int,
    entriesByDay: Map<LocalDate, List<CalendarEntry>>,
    onMonthInSight: (YearMonth) -> Unit,
    onPickDay: (LocalDate, TransformOrigin) -> Unit,
    onSelectListDay: (LocalDate) -> Unit,
    onOpenTodo: (String) -> Unit,
    onToggleDone: ((String, Boolean) -> Unit)?,
    onShowDay: (LocalDate) -> Unit,
    onMove: ((String, TodoDue) -> Unit)?,
    onReschedule: ((String) -> Unit)?,
    modifier: Modifier = Modifier,
    stepNonce: Int = 0,
    deviceEventsByDay: Map<LocalDate, List<DeviceCalendarEvent>> = emptyMap(),
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit = {},
) {
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    val density = LocalDensity.current
    val fontScale = density.fontScale.coerceIn(1f, CalendarTokens.textScaleMaximum)
    val drawnStyle = if (style == CalendarMonthStyle.Stacked && fontScale >= StackedCompactFontScaleCutoff) {
        CalendarMonthStyle.Compact
    } else {
        style
    }

    var centerMonth by remember { mutableStateOf(YearMonth.from(anchor)) }
    val months = remember(centerMonth) { monthWindow(centerMonth, MonthScrollRadius) }
    val anchorMonth = YearMonth.from(anchor)
    val initialIndex = remember { months.indexOf(anchorMonth).coerceAtLeast(0) }
    val listState = rememberLazyListState(initialFirstVisibleItemIndex = initialIndex)
    var lastScrolledAnchorMonth by remember { mutableStateOf(anchorMonth) }
    var pendingAnchorMonth by remember { mutableStateOf<YearMonth?>(null) }
    var handledStepNonce by remember { mutableIntStateOf(stepNonce) }
    var handledRefocus by remember { mutableIntStateOf(0) }
    var recenteredForRefocus by remember { mutableStateOf(false) }

    // Scroll whenever anchorMonth changes from outside (including List cross-month stepping),
    // after recentering, or when an explicit Month step button (< / >) increments stepNonce;
    // tapping a different day inside the same month under List style leaves stepNonce unchanged
    // and keeps the current scroll position.
    LaunchedEffect(anchorMonth, stepNonce, months) {
        val stepped = stepNonce > handledStepNonce
        val target = pendingAnchorMonth ?: anchorMonth
        if (!stepped && pendingAnchorMonth == null && target == lastScrolledAnchorMonth) return@LaunchedEffect
        val idx = months.indexOf(target)
        if (idx < 0) {
            pendingAnchorMonth = target
            centerMonth = target
        } else {
            handledStepNonce = stepNonce
            pendingAnchorMonth = null
            lastScrolledAnchorMonth = target
            listState.scrollToItem(idx)
        }
    }

    LaunchedEffect(refocus, months) {
        if (refocus > handledRefocus) {
            val todayMonth = YearMonth.from(today)
            val idx = months.indexOf(todayMonth)
            if (idx < 0) {
                recenteredForRefocus = true
                centerMonth = todayMonth
            } else {
                handledRefocus = refocus
                pendingAnchorMonth = null
                lastScrolledAnchorMonth = todayMonth
                if (recenteredForRefocus) {
                    recenteredForRefocus = false
                    listState.scrollToItem(idx)
                } else {
                    listState.animateScrollToItem(idx)
                }
            }
        }
    }

    val currentOnMonthInSight by rememberUpdatedState(onMonthInSight)
    LaunchedEffect(listState, months) {
        snapshotFlow { listState.firstVisibleItemIndex }
            .distinctUntilChanged()
            .collect { idx ->
                months.getOrNull(idx)?.let { currentOnMonthInSight(it) }
            }
    }

    var drag by remember { mutableStateOf<CalendarDrag?>(null) }
    val viewport = remember { Placed() }
    val dayBounds = remember { mutableMapOf<LocalDate, Rect>() }
    val haptics = rememberHaptics()

    val dayUnder: (CalendarDrag) -> LocalDate? = { d ->
        val vp = viewport.coordinates
        if (vp == null || !vp.isAttached) null
        else {
            val inWindow = vp.localToWindow(d.finger)
            dayBounds.entries.firstOrNull { (_, rect) -> rect.contains(inWindow) }?.key
        }
    }
    val target by remember(drag) { derivedStateOf { drag?.let(dayUnder) } }

    LaunchedEffect(drag) {
        if (drag == null) return@LaunchedEffect
        snapshotFlow { target }.drop(1).collect { if (it != null) haptics(Haptic.Selection) }
    }
    LaunchedEffect(drag) {
        val d = drag ?: return@LaunchedEffect
        val edge = with(density) { CalendarTokens.dragEdge.toPx() }
        val by = with(density) { CalendarTokens.dragScroll.toPx() }
        snapshotFlow {
            val height = viewport.coordinates?.size?.height?.toFloat() ?: 0f
            if (height <= 0f) 0 else edgeScroll(d.finger.y, height, edge)
        }.collectLatest { way ->
            while (way != 0) {
                withFrameNanos { }
                if (listState.scrollBy(way * by) == 0f) break
            }
        }
    }

    val moves = onMove?.let { move ->
        EntryMoves(
            lift = { entry, chip, at ->
                viewport.coordinates?.takeIf { it.isAttached && chip.isAttached }?.let { vp ->
                    drag = CalendarDrag(entry, at, chip.size, vp.localPositionOf(chip, at))
                    haptics(Haptic.Tap)
                }
            },
            carry = { chip, at ->
                val d = drag
                val vp = viewport.coordinates
                if (d != null && vp != null && vp.isAttached && chip.isAttached) {
                    d.finger = vp.localPositionOf(chip, at)
                }
            },
            drop = {
                val d = drag
                drag = null
                val day = d?.let(dayUnder)
                if (d != null && day != null) move(d.entry.todoId, d.entry.dropOnDay(day, zone))
            },
            cancel = { id -> if (id == null || drag?.entry?.todoId == id) drag = null },
        )
    }
    DisposableEffect(Unit) {
        onDispose { drag = null }
    }

    val hasLunar = remember(locale) { TodoCalendarLunar.dayLabel(anchor, locale, zone) != null }
    val cellHeight = if (drawnStyle == CalendarMonthStyle.Stacked) {
        (CalendarTokens.monthCell + if (hasLunar) Tokens.Space.Standard.xl else Tokens.Space.Standard.flush) * fontScale
    } else {
        CalendarTokens.monthCell * 0.62f * fontScale
    }

    Column(modifier.fillMaxSize().testTag("todo-calendar-months")) {
        WeekdayHeaderRow(firstDay = firstDay, locale = locale)
        Box(
            Modifier
                .weight(1f)
                .fillMaxWidth()
                .onGloballyPositioned { viewport.coordinates = it },
        ) {
            LazyColumn(
                state = listState,
                userScrollEnabled = drag == null,
                modifier = Modifier.fillMaxSize().testTag("todo-calendar-months-list"),
            ) {
                items(months, key = { it.toString() }) { ym ->
                    MonthBlock(
                        ym = ym,
                        anchor = anchor,
                        today = today,
                        firstDay = firstDay,
                        locale = locale,
                        zone = zone,
                        style = style,
                        drawnStyle = drawnStyle,
                        wide = wide,
                        cellHeight = cellHeight,
                        entriesByDay = entriesByDay,
                        deviceEventsByDay = deviceEventsByDay,
                        liftedId = drag?.entry?.todoId,
                        dropTargetDay = target,
                        moves = if (drawnStyle == CalendarMonthStyle.Stacked) moves else null,
                        onReschedule = onReschedule,
                        onOpenDeviceEvent = onOpenDeviceEvent,
                        onDayBounds = { day, rect -> dayBounds[day] = rect },
                        onDayDisposed = { day -> dayBounds.remove(day) },
                        onPickDay = { day, pivot ->
                            if (style == CalendarMonthStyle.List) onSelectListDay(day) else onPickDay(day, pivot)
                        },
                    )
                }
            }
            drag?.let { d ->
                CalendarDragGhost(d, target?.let { dueWords(d.entry.dropOnDay(it, zone), locale, zone, now) })
            }
        }
        if (style == CalendarMonthStyle.List) {
            MonthListStylePanel(
                day = anchor,
                entries = entriesByDay[anchor].orEmpty(),
                deviceEvents = deviceEventsByDay[anchor].orEmpty(),
                locale = locale,
                zone = zone,
                onOpenTodo = onOpenTodo,
                onOpenDeviceEvent = onOpenDeviceEvent,
                onToggleDone = onToggleDone,
                onShowDay = { onShowDay(anchor) },
                onReschedule = onReschedule,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
        }
    }
}

@Composable
private fun WeekdayHeaderRow(firstDay: DayOfWeek, locale: Locale) {
    val palette = PersonaTheme.palette
    val days = remember(firstDay) { weekdays(firstDay) }
    Row(
        Modifier
            .fillMaxWidth()
            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xs),
    ) {
        for (dow in days) {
            val isWeekendDay = dow == DayOfWeek.SATURDAY || dow == DayOfWeek.SUNDAY
            Text(
                text = dow.getDisplayName(TextStyle.NARROW, locale),
                style = PersonaTheme.type.micro,
                color = if (isWeekendDay) palette.ink3 else palette.ink2,
                maxLines = 1,
                textAlign = TextAlign.Center,
                modifier = Modifier.weight(1f),
            )
        }
    }
}

@Composable
private fun MonthBlock(
    ym: YearMonth,
    anchor: LocalDate,
    today: LocalDate,
    firstDay: DayOfWeek,
    locale: Locale,
    zone: ZoneId,
    style: CalendarMonthStyle,
    drawnStyle: CalendarMonthStyle,
    wide: Boolean,
    cellHeight: Dp,
    entriesByDay: Map<LocalDate, List<CalendarEntry>>,
    deviceEventsByDay: Map<LocalDate, List<DeviceCalendarEvent>>,
    liftedId: String?,
    dropTargetDay: LocalDate?,
    moves: EntryMoves?,
    onReschedule: ((String) -> Unit)?,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit,
    onDayBounds: (LocalDate, Rect) -> Unit,
    onDayDisposed: (LocalDate) -> Unit,
    onPickDay: (LocalDate, TransformOrigin) -> Unit,
) {
    val palette = PersonaTheme.palette
    val lineColor = palette.line
    val grid = remember(ym, firstDay) { monthGrid(ym, firstDay) }
    val rows = (grid.lead + grid.days.size + 6) / 7
    val sameYear = ym.year == anchor.year
    val title = remember(ym, sameYear, locale) {
        val pattern = if (sameYear) DateFormat.getBestDateTimePattern(locale, "MMMM")
        else DateFormat.getBestDateTimePattern(locale, "yMMMM")
        DateTimeFormatter.ofPattern(pattern, locale).format(ym)
    }
    val isCurrentMonth = ym == YearMonth.from(today)

    Column(Modifier.fillMaxWidth().testTag("todo-calendar-month-block-$ym")) {
        Text(
            text = title,
            style = PersonaTheme.type.title,
            color = if (isCurrentMonth) palette.danger.dot else palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.s)
                .semantics { heading() }
                .testTag("todo-calendar-month-heading-$ym"),
        )
        for (r in 0 until rows) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .height(cellHeight)
                    .drawBehind { drawLine(lineColor, Offset.Zero, Offset(size.width, 0f), Stroke.HairlineWidth) },
            ) {
                for (c in 0 until 7) {
                    val idx = r * 7 + c - grid.lead
                    val day = grid.days.getOrNull(idx)
                    if (day == null) {
                        Spacer(
                            Modifier
                                .weight(1f)
                                .fillMaxHeight()
                                .drawBehind {
                                    if (c > 0) drawLine(lineColor, Offset.Zero, Offset(0f, size.height), Stroke.HairlineWidth)
                                },
                        )
                    } else {
                        val pivot = TransformOrigin(
                            pivotFractionX = (c + 0.5f) / 7f,
                            pivotFractionY = ((r + 1f) / (rows + 1f)).coerceIn(0.15f, 0.85f),
                        )
                        val isPicked = style == CalendarMonthStyle.List && day == anchor
                        MonthDayCell(
                            day = day,
                            today = day == today,
                            picked = isPicked,
                            highlightTodayDisc = style != CalendarMonthStyle.List,
                            drawnStyle = drawnStyle,
                            wide = wide,
                            entries = entriesByDay[day].orEmpty(),
                            deviceEvents = deviceEventsByDay[day].orEmpty(),
                            locale = locale,
                            zone = zone,
                            liftedId = liftedId,
                            dropTarget = dropTargetDay == day,
                            moves = moves,
                            onReschedule = onReschedule,
                            onOpenDeviceEvent = onOpenDeviceEvent,
                            onBounds = { onDayBounds(day, it) },
                            onDisposed = { onDayDisposed(day) },
                            onPick = { onPickDay(day, pivot) },
                            modifier = Modifier
                                .weight(1f)
                                .fillMaxHeight()
                                .drawBehind {
                                    if (c > 0) drawLine(lineColor, Offset.Zero, Offset(0f, size.height), Stroke.HairlineWidth)
                                },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun MonthDayCell(
    day: LocalDate,
    today: Boolean,
    picked: Boolean,
    highlightTodayDisc: Boolean,
    drawnStyle: CalendarMonthStyle,
    wide: Boolean,
    entries: List<CalendarEntry>,
    deviceEvents: List<DeviceCalendarEvent>,
    locale: Locale,
    zone: ZoneId,
    liftedId: String?,
    dropTarget: Boolean,
    moves: EntryMoves?,
    onReschedule: ((String) -> Unit)?,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit,
    onBounds: (Rect) -> Unit,
    onDisposed: () -> Unit,
    onPick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val res = agentResources()
    val stackedItems = remember(entries, deviceEvents) {
        entries.map { MonthStackedItem.TodoItem(it) } + deviceEvents.map { MonthStackedItem.EventItem(it) }
    }
    val fit = fitDay(stackedItems, CalendarTokens.monthLines)
    val lunar = remember(day, locale, zone) { TodoCalendarLunar.dayLabel(day, locale, zone) }
    val spoken = remember(day, entries, deviceEvents, locale, lunar) {
        val dateText = DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMMdEEEE"), locale).format(day)
        (listOfNotNull(dateText, lunar) + entries.map { it.title } + deviceEvents.map { it.title.ifBlank { res.getString(R.string.agents_todo_calendar_event_untitled) } }).joinToString(", ")
    }
    val actions = if (onReschedule == null) emptyList() else entries.map { e ->
        CustomAccessibilityAction(res.getString(R.string.agents_todo_calendar_change_due_of, e.title)) {
            onReschedule(e.todoId)
            true
        }
    }
    val ringShape = RoundedCornerShape(CalendarTokens.chipRadius)

    DisposableEffect(day) {
        onDispose { onDisposed() }
    }

    Column(
        modifier
            .onGloballyPositioned { coords -> if (coords.isAttached) onBounds(coords.boundsInWindow()) }
            .clickable(onClick = onPick)
            .clearAndSetSemantics {
                contentDescription = spoken
                role = Role.Button
                selected = picked
                testTag = "todo-calendar-day-$day"
                onClick { onPick(); true }
                if (actions.isNotEmpty()) customActions = actions
            }
            .then(
                if (dropTarget) Modifier.background(palette.accentSoft, ringShape).border(CalendarTokens.dropRing, palette.accent, ringShape)
                else Modifier,
            )
            .padding(horizontal = Tokens.Space.xxs, vertical = Tokens.Space.xs),
        horizontalAlignment = if (wide && drawnStyle == CalendarMonthStyle.Stacked) Alignment.Start else Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        CalendarDayFigure(
            day = day,
            today = today,
            picked = picked || (highlightTodayDisc && today),
            lunar = lunar,
        )
        if (drawnStyle == CalendarMonthStyle.Stacked) {
            for (item in fit.shown) {
                when (item) {
                    is MonthStackedItem.TodoItem -> MonthStackedLine(
                        entry = item.entry,
                        lifted = item.entry.todoId == liftedId,
                        moves = moves,
                    )
                    is MonthStackedItem.EventItem -> MonthStackedDeviceEventLine(
                        event = item.event,
                        onOpen = if (wide) {
                            { onOpenDeviceEvent(item.event) }
                        } else null,
                    )
                }
            }
            if (fit.more > 0) {
                val overdueHidden = stackedItems.drop(fit.shown.size)
                    .any { it is MonthStackedItem.TodoItem && it.entry.overdue && !it.entry.done }
                Text(
                    text = stringResource(R.string.agents_todo_calendar_more, fit.more),
                    style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                    color = if (overdueHidden) palette.danger.text else palette.accent,
                    maxLines = 1,
                    softWrap = false,
                    modifier = Modifier
                        .clip(CircleShape)
                        .background(if (overdueHidden) palette.danger.tint else palette.accentSoft)
                        .padding(horizontal = Tokens.Space.xs),
                )
            }
        } else {
            CalendarEntryDots(entries = entries.filter { !it.done }, deviceEvents = deviceEvents)
        }
    }
}

/**
 * Shared day number + optional Simplified Chinese lunar label (#19237):
 * today in a red disc (or red text when another day is picked), picked day in an inverted ink disc,
 * and weekend figures quieter.
 */
@Composable
internal fun CalendarDayFigure(
    day: LocalDate,
    today: Boolean,
    picked: Boolean,
    lunar: String?,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val fontScale = LocalDensity.current.fontScale.coerceIn(1f, CalendarTokens.textScaleMaximum)
    val discSize = CalendarTokens.dayMark * fontScale
    val discColor = when {
        picked && today -> palette.danger.dot
        picked -> palette.ink
        else -> null
    }
    val textColor = when {
        picked && today -> Tokens.Common.Light.onCountBadge
        picked -> palette.background
        today -> palette.danger.text
        isWeekend(day) -> palette.ink3
        else -> palette.ink
    }
    Column(
        modifier,
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.flush),
    ) {
        Box(
            Modifier
                .size(discSize)
                .clip(CircleShape)
                .then(if (discColor != null) Modifier.background(discColor) else Modifier),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = day.dayOfMonth.toString(),
                style = if (picked || today) PersonaTheme.type.micro.copy(fontWeight = FontWeight.Bold) else PersonaTheme.type.micro,
                color = textColor,
                maxLines = 1,
                softWrap = false,
            )
        }
        if (lunar != null) {
            Text(
                text = lunar,
                style = PersonaTheme.type.micro,
                color = if (today && !picked) palette.danger.text else palette.ink3,
                maxLines = 1,
                softWrap = false,
                overflow = TextOverflow.Clip,
                modifier = Modifier.testTag("todo-calendar-lunar-$day"),
            )
        }
    }
}

/** Up to [CalendarTokens.stripDots] indicators: circular dots for open to-dos and thin color bars for device events. */
@Composable
internal fun CalendarEntryDots(
    entries: List<CalendarEntry>,
    deviceEvents: List<DeviceCalendarEvent> = emptyList(),
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val shownTodos = entries.take(CalendarTokens.stripDots)
    val remaining = (CalendarTokens.stripDots - shownTodos.size).coerceAtLeast(0)
    val shownEvents = deviceEvents.take(remaining)
    Row(
        modifier.height(CalendarTokens.stripDot),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (e in shownTodos) {
            Box(Modifier.size(CalendarTokens.stripDot).clip(CircleShape).background(palette.entryColors(e).dot))
        }
        for (ev in shownEvents) {
            Box(
                Modifier
                    .size(width = CalendarTokens.edge, height = CalendarTokens.stripDot)
                    .clip(CircleShape)
                    .background(ev.resolvedColor(palette.accent)),
            )
        }
    }
}

/**
 * Stacked month line (#19237): tick ring (filled when done, red when overdue) + single-line title,
 * preserving long-press drag-to-reschedule across days.
 */
@Composable
private fun MonthStackedLine(
    entry: CalendarEntry,
    lifted: Boolean,
    moves: EntryMoves?,
) {
    val palette = PersonaTheme.palette
    val placed = remember { Placed() }
    val current by rememberUpdatedState(entry)
    val handler by rememberUpdatedState(moves)
    val strike = if (entry.done) TextDecoration.LineThrough else null

    Row(
        Modifier
            .fillMaxWidth()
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
            .stableAlpha(
                when {
                    lifted -> CalendarTokens.liftedFade
                    entry.done -> CalendarTokens.doneFade
                    else -> 1f
                },
            ),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        if (entry.done) {
            JIcon(PersonaIcons.successFilled, null, size = Tokens.Size.dotL, selected = true, tint = palette.accent)
        } else {
            Box(
                Modifier
                    .size(Tokens.Size.dotL)
                    .border(
                        width = Tokens.Size.line,
                        color = if (entry.overdue) palette.danger.dot else palette.ink3,
                        shape = CircleShape,
                    ),
            )
        }
        Text(
            text = entry.title,
            style = PersonaTheme.type.micro.copy(textDecoration = strike),
            color = when {
                entry.done -> palette.ink3
                entry.overdue -> palette.danger.text
                else -> palette.ink
            },
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

/** Bottom panel of [CalendarMonthStyle.List]: selected day's date (+ lunar) and its to-dos with tick + Undo. */
@Composable
private fun MonthListStylePanel(
    day: LocalDate,
    entries: List<CalendarEntry>,
    deviceEvents: List<DeviceCalendarEvent> = emptyList(),
    locale: Locale,
    zone: ZoneId,
    onOpenTodo: (String) -> Unit,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit = {},
    onToggleDone: ((String, Boolean) -> Unit)?,
    onShowDay: () -> Unit,
    onReschedule: ((String) -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val ordered = remember(entries) { entries.sortedWith(CalendarDaySheetOrder) }
    Column(modifier.testTag("todo-calendar-list-panel")) {
        Box(Modifier.fillMaxWidth().height(Tokens.Size.line).background(palette.line))
        Row(
            Modifier
                .fillMaxWidth()
                .padding(start = Tokens.Space.l, end = Tokens.Space.s, top = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            CalendarDateLine(
                day = day,
                locale = locale,
                zone = zone,
                alignment = Alignment.Start,
                modifier = Modifier.weight(1f),
            )
            JTextButton(
                text = stringResource(R.string.agents_todo_calendar_show_day),
                onClick = onShowDay,
                modifier = Modifier.testTag("todo-calendar-list-show-day"),
            )
        }
        Column(
            Modifier
                .weight(1f)
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.xs),
        ) {
            if (ordered.isEmpty() && deviceEvents.isEmpty()) {
                Text(
                    text = stringResource(R.string.agents_todo_calendar_nothing_due),
                    style = PersonaTheme.type.caption,
                    color = palette.ink3,
                    modifier = Modifier.padding(vertical = Tokens.Space.m),
                )
            } else {
                for (e in ordered) {
                    CalendarDayListRow(
                        entry = e,
                        locale = locale,
                        onToggleDone = onToggleDone?.let { toggle -> { toggle(e.todoId, !e.done) } },
                        onReschedule = onReschedule?.let { resched -> { resched(e.todoId) } },
                        onOpen = { onOpenTodo(e.todoId) },
                    )
                }
                for (ev in deviceEvents) {
                    DeviceEventListRow(
                        event = ev,
                        locale = locale,
                        zone = zone,
                        onOpen = { onOpenDeviceEvent(ev) },
                    )
                }
            }
        }
    }
}

/** Shared day date line: Gregorian full date + Simplified Chinese lunar full date underneath. */
@Composable
internal fun CalendarDateLine(
    day: LocalDate,
    locale: Locale,
    zone: ZoneId,
    modifier: Modifier = Modifier,
    alignment: Alignment.Horizontal = Alignment.CenterHorizontally,
    tag: String = "todo-calendar-date-line",
) {
    val palette = PersonaTheme.palette
    val title = remember(day, locale) {
        DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMdEEE"), locale).format(day)
    }
    val lunar = remember(day, locale, zone) { TodoCalendarLunar.fullDateLabel(day, locale, zone) }
    Column(
        modifier
            .padding(vertical = Tokens.Space.xxs)
            .semantics(mergeDescendants = true) { heading() }
            .testTag(tag),
        horizontalAlignment = alignment,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.flush),
    ) {
        Text(
            text = title,
            style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.SemiBold),
            color = palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (lunar != null) {
            Text(
                text = lunar,
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.testTag("todo-calendar-date-lunar"),
            )
        }
    }
}

/** Interactive to-do row with tick ring (Undo-backed), title, due time, marks, and status tag. */
@Composable
internal fun CalendarDayListRow(
    entry: CalendarEntry,
    locale: Locale,
    onToggleDone: (() -> Unit)?,
    onReschedule: (() -> Unit)?,
    onOpen: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val changeDue = stringResource(R.string.agents_todo_calendar_change_due_action)
    val whenText = entryWhen(entry, locale)
    Row(
        Modifier
            .fillMaxWidth()
            .clickable(onClick = onOpen)
            .then(
                if (onReschedule == null) Modifier
                else Modifier.semantics {
                    customActions = listOf(CustomAccessibilityAction(changeDue) { onReschedule(); true })
                },
            )
            .stableAlpha(if (entry.done) CalendarTokens.doneFade else 1f)
            .padding(vertical = Tokens.Space.s)
            .testTag("todo-calendar-list-entry-${entry.todoId}"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        if (onToggleDone != null) {
            CalendarTickButton(entry = entry, onToggle = onToggleDone)
        } else {
            Box(Modifier.size(CalendarTokens.dot).clip(CircleShape).background(palette.entryColors(entry).dot))
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                text = entry.title,
                style = PersonaTheme.type.body.copy(textDecoration = if (entry.done) TextDecoration.LineThrough else null),
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = whenText,
                style = PersonaTheme.type.caption,
                color = if (entry.overdue) palette.danger.text else palette.ink3,
                maxLines = 1,
            )
        }
        if (entry.high) {
            JIcon(PersonaIcons.highPriority, stringResource(R.string.agents_todo_priority_high), size = Tokens.Space.l, tint = palette.cautionText)
        }
        if (entry.reminding) {
            JIcon(PersonaIcons.reminder, stringResource(R.string.agents_todo_calendar_reminder), size = Tokens.Space.l, tint = palette.ink3)
        }
        entry.restStatus?.let { TodoRestStatusTag(it) } ?: JTag(entry.state.label)
    }
}

/** Shared tick circle button for calendar rows and timeline lines (#19237): marks done or reopens with Undo. */
@Composable
internal fun CalendarTickButton(
    entry: CalendarEntry,
    onToggle: () -> Unit,
    compact: Boolean = false,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val stateWord = stringResource(if (entry.done) R.string.agents_todo_calendar_tick_done else R.string.agents_todo_calendar_tick_not_done)
    val actionLabel = stringResource(if (entry.done) R.string.agents_todo_reopen else R.string.agents_todo_done_action)
    val boxSize = if (compact) Tokens.Size.iconXS else Tokens.Space.Standard.xl
    val glyphSize = if (compact) Tokens.Size.markS else Tokens.Size.badge
    Box(
        modifier
            .size(boxSize)
            .clip(CircleShape)
            .clickable(onClickLabel = actionLabel, role = Role.Checkbox, onClick = onToggle)
            .clearAndSetSemantics {
                contentDescription = "${entry.title}, $stateWord"
                role = Role.Checkbox
                toggleableState = ToggleableState(entry.done)
                testTag = "todo-calendar-tick-${entry.todoId}"
                onClick(label = actionLabel) { onToggle(); true }
            },
        contentAlignment = Alignment.Center,
    ) {
        if (entry.done) {
            JIcon(PersonaIcons.successFilled, null, size = glyphSize, selected = true, tint = palette.accent)
        } else {
            Box(
                Modifier
                    .size(glyphSize)
                    .border(
                        width = Tokens.Size.lineMedium,
                        color = if (entry.overdue) palette.danger.dot else palette.ink3,
                        shape = CircleShape,
                    ),
            )
        }
    }
}
