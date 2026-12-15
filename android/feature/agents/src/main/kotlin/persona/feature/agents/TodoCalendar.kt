package persona.feature.agents

import android.content.Context
import android.content.SharedPreferences
import android.database.ContentObserver
import android.icu.text.DateIntervalFormat
import android.icu.util.DateInterval
import android.os.Handler
import android.os.Looper
import android.provider.CalendarContract
import android.text.format.DateFormat
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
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
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.TransformOrigin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.layout.LayoutCoordinates
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntSize
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoState
import persona.core.designsystem.CalendarTokens
import persona.core.designsystem.JAction
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JDatePickerDialog
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JMenu
import persona.core.designsystem.JRow
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.JTextButton
import persona.core.designsystem.JTextField
import persona.core.designsystem.JTimePickerDialog
import persona.core.designsystem.PersonaPalette
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.StatusColors
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding
import persona.core.designsystem.stableAlpha
import persona.core.domain.tasks.CalendarDefaultHourHeightDp
import persona.core.domain.tasks.CalendarDaySheetOrder
import persona.core.domain.tasks.CalendarEntry
import persona.core.domain.tasks.CalendarLevel
import persona.core.domain.tasks.CalendarMode
import persona.core.domain.tasks.CalendarMonthStyle
import persona.core.domain.tasks.CalendarMorning
import persona.core.domain.tasks.DefaultDueTime
import persona.core.domain.tasks.calendarEntries
import persona.core.domain.tasks.calendarLevelDays
import persona.core.domain.tasks.clampBaseHourHeightDp
import persona.core.domain.tasks.stepLevelAnchor
import persona.core.domain.tasks.undatedCount
import persona.core.domain.tasks.weekStart
import java.text.FieldPosition
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.LocalTime
import java.time.YearMonth
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale
import kotlin.math.roundToInt

// The to-dos calendar (#2046, #4200, #19237, docs/assistant/todos.md "Calendar"):
// Year / vertically scrolling Month (Stacked, Compact, List) / Single Day / Multi-Day (Week on tablet),
// Simplified Chinese lunar dates, finger-following paging with system edge-back gesture safety,
// half-hour single-line timeline with overlap folding, hold-to-add, pinch-to-zoom, and full 24:00 bottom room.

/** The to-dos page's three views: list, calendar, or board. */
internal enum class TodosView { List, Calendar, Board }

/**
 * Per-device calendar preferences kept for the to-dos page (#19237, iOS `todos.calendar.*`):
 * view, hierarchy level, phone day-level preference, month style, pinched hour height, and Show Done.
 */
internal class TodoCalendarPrefs(context: Context) {
    internal val prefs: SharedPreferences =
        context.applicationContext.getSharedPreferences(TodoCalendarPrefsName, Context.MODE_PRIVATE)

    var view: TodosView
        get() = when (prefs.getString("view", null)) {
            "calendar" -> TodosView.Calendar
            "board" -> TodosView.Board
            else -> TodosView.List
        }
        set(value) = prefs.edit().putString(
            "view",
            when (value) {
                TodosView.List -> "list"
                TodosView.Calendar -> "calendar"
                TodosView.Board -> "board"
            },
        ).apply()

    /** Active hierarchy level (Day, Week/Multi-Day, Month, Year), persisted in `"mode"`. */
    var level: CalendarLevel
        get() = CalendarLevel.parse(prefs.getString("mode", null))
        set(value) = prefs.edit().putString("mode", value.name.lowercase(Locale.ROOT)).apply()

    /** Backward-compatible accessor for the three legacy spans. */
    var mode: CalendarMode
        get() = level.toLegacyMode() ?: CalendarMode.Month
        set(value) {
            level = CalendarLevel.fromLegacyMode(value)
        }

    /** Last used day level on phone (Single Day vs Multi-Day), opened when diving into a day from Month. */
    var dayLevel: CalendarLevel
        get() = when (CalendarLevel.parse(prefs.getString("day_level", null))) {
            CalendarLevel.Week -> CalendarLevel.Week
            else -> CalendarLevel.Day
        }
        set(value) {
            if (value == CalendarLevel.Day || value == CalendarLevel.Week) {
                prefs.edit().putString("day_level", value.name.lowercase(Locale.ROOT)).apply()
            }
        }

    /** Month display style (Stacked, Compact, List), persisted per device. */
    var monthStyle: CalendarMonthStyle
        get() = CalendarMonthStyle.parse(prefs.getString("month_style", null))
        set(value) = prefs.edit().putString("month_style", value.name.lowercase(Locale.ROOT)).apply()

    /** Base hour height in dp (40–150 dp/h at fontScale 1.0), persisted per device. */
    var hourHeightDp: Float
        get() = clampBaseHourHeightDp(prefs.getFloat("hour_height_dp", CalendarDefaultHourHeightDp))
        set(value) = prefs.edit().putFloat("hour_height_dp", clampBaseHourHeightDp(value)).apply()

    var showDone: Boolean
        get() = prefs.getBoolean("show_done", true)
        set(value) = prefs.edit().putBoolean("show_done", value).apply()

    /** Opt-in read-only local device calendar event overlay (#19237 Part 2, default off). */
    var showDeviceEvents: Boolean
        get() = prefs.getBoolean(TodoCalendarShowDeviceEventsKey, false)
        set(value) = prefs.edit().putBoolean(TodoCalendarShowDeviceEventsKey, value).apply()
}

/** Reactive holder over [TodoCalendarPrefs] so callers keep one remember slot for all calendar preferences. */
@Stable
internal class TodoCalendarState(internal val prefs: TodoCalendarPrefs) {
    var view by mutableStateOf(prefs.view)
        private set
    var showDone by mutableStateOf(prefs.showDone)
        private set
    var showDeviceEvents by mutableStateOf(prefs.showDeviceEvents)
        private set
    var level by mutableStateOf(prefs.level)
        private set
    var dayLevel by mutableStateOf(prefs.dayLevel)
        private set
    var monthStyle by mutableStateOf(prefs.monthStyle)
        private set
    var hourHeightDp by mutableStateOf(prefs.hourHeightDp)
        private set

    fun selectView(next: TodosView) {
        view = next
        prefs.view = next
    }

    fun selectShowDone(next: Boolean) {
        showDone = next
        prefs.showDone = next
    }

    fun selectShowDeviceEvents(next: Boolean) {
        showDeviceEvents = next
        prefs.showDeviceEvents = next
    }

    /** Syncs external preference changes (e.g. from Settings > Phone data) into state. */
    fun refreshDeviceEventsPreference() {
        val stored = prefs.showDeviceEvents
        if (showDeviceEvents != stored) showDeviceEvents = stored
    }

    fun selectLevel(next: CalendarLevel) {
        level = next
        prefs.level = next
        if (next == CalendarLevel.Day || next == CalendarLevel.Week) {
            dayLevel = next
            prefs.dayLevel = next
        }
    }

    fun selectMonthStyle(next: CalendarMonthStyle) {
        monthStyle = next
        prefs.monthStyle = next
    }

    fun selectHourHeightDp(next: Float) {
        val clamped = clampBaseHourHeightDp(next)
        hourHeightDp = clamped
        prefs.hourHeightDp = clamped
    }
}

@Composable
internal fun rememberTodoCalendarState(context: Context): TodoCalendarState {
    val state = remember(context) { TodoCalendarState(TodoCalendarPrefs(context)) }
    DisposableEffect(state) {
        val listener = SharedPreferences.OnSharedPreferenceChangeListener { _, key ->
            if (key == TodoCalendarShowDeviceEventsKey) state.refreshDeviceEventsPreference()
        }
        state.prefs.prefs.registerOnSharedPreferenceChangeListener(listener)
        onDispose { state.prefs.prefs.unregisterOnSharedPreferenceChangeListener(listener) }
    }
    return state
}

/** Calendar tab content hosted inside [TodosScreen] so the screen composable stays within the Compose budget. */
@Composable
internal fun TodosCalendarPane(
    calendarState: TodoCalendarState,
    anchor: LocalDate,
    onAnchor: (LocalDate) -> Unit,
    todos: List<Todo>,
    sessionLookup: (SessionKey) -> Session?,
    now: Instant,
    padding: androidx.compose.foundation.layout.PaddingValues,
    viewBar: @Composable (Modifier) -> Unit,
    history: TodoHistoryControls?,
    onOpenTodo: (String) -> Unit,
    onToggleDone: ((Todo, Boolean) -> Unit)?,
    onMove: ((String, TodoDue) -> Unit)?,
    onAdd: ((CalendarSlot) -> Unit)?,
) {
    Column(Modifier.fillMaxSize().padding(top = padding.calculateTopPadding() + Tokens.Space.s)) {
        viewBar(Modifier.padding(horizontal = Tokens.Space.l))
        if (calendarState.showDone && history != null) {
            TodoHistoryAction(history, Modifier.padding(horizontal = Tokens.Space.l).testTag("todo-history-calendar"))
        }
        TodoCalendar(
            level = calendarState.level,
            onLevel = calendarState::selectLevel,
            dayLevel = calendarState.dayLevel,
            monthStyle = calendarState.monthStyle,
            hourHeightDp = calendarState.hourHeightDp,
            onHourHeightChange = calendarState::selectHourHeightDp,
            anchor = anchor,
            onAnchor = onAnchor,
            todos = todos,
            sessionLookup = sessionLookup,
            showDone = calendarState.showDone,
            showDeviceEvents = calendarState.showDeviceEvents,
            now = now,
            onOpenTodo = onOpenTodo,
            bottomPadding = padding.calculateBottomPadding(),
            modifier = Modifier.weight(1f),
            onToggleDone = onToggleDone?.let { toggle -> { id, done -> todos.firstOrNull { it.id == id }?.let { toggle(it, done) } } },
            onMove = onMove,
            onAdd = onAdd,
        )
    }
}

/**
 * Top bar of the to-dos page:
 * - List / Board: List | Calendar | Board + list controls.
 * - Calendar on phone (<600dp): List | Calendar | Board + contextual level menu (Single Day / Multi-Day on Day level,
 *   Stacked / Compact / List on Month level) + Calendar options menu ("Show done").
 * - Calendar on tablet (>=600dp): List | Calendar | Board + Month style menu (when on Month) + Day · Week · Month · Year
 *   segmented control + Calendar options menu.
 */
@Composable
internal fun TodosViewBar(
    view: TodosView,
    onView: (TodosView) -> Unit,
    showDone: Boolean,
    onShowDone: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
    level: CalendarLevel = CalendarLevel.Month,
    onLevel: (CalendarLevel) -> Unit = {},
    monthStyle: CalendarMonthStyle = CalendarMonthStyle.Stacked,
    onMonthStyle: (CalendarMonthStyle) -> Unit = {},
    showDeviceEvents: Boolean = false,
    onShowDeviceEvents: ((Boolean) -> Unit)? = null,
    listControls: (@Composable () -> Unit)? = null,
) {
    val views = @Composable {
        JSegmented(
            listOf(
                JSegment(stringResource(R.string.agents_todos_view_list)),
                JSegment(stringResource(R.string.agents_todos_view_calendar)),
                JSegment(stringResource(R.string.agents_todos_view_board)),
            ),
            selected = view.ordinal,
            onSelect = { onView(TodosView.entries[it]) },
            modifier = Modifier.testTag("todos-view"),
        )
    }
    if (view == TodosView.List) {
        Row(modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            views()
            Spacer(Modifier.weight(1f))
            listControls?.invoke()
        }
        return
    }
    if (view == TodosView.Board) {
        Row(modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            views()
        }
        return
    }

    BoxWithConstraints(modifier.fillMaxWidth()) {
        val wide = maxWidth >= CalendarTokens.wide
        val gap = Tokens.Space.s
        val lineGap = Tokens.Space.s
        Layout(
            content = {
                views()
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    if (level == CalendarLevel.Month) {
                        MonthStyleMenuButton(style = monthStyle, onSelect = onMonthStyle)
                    }
                    if (!wide) {
                        if (level == CalendarLevel.Day || level == CalendarLevel.Week) {
                            DayLevelMenuButton(level = level, onSelect = onLevel)
                        }
                    } else {
                        JSegmented(
                            listOf(
                                JSegment(stringResource(R.string.agents_todo_calendar_mode_day)),
                                JSegment(stringResource(R.string.agents_todo_calendar_mode_week)),
                                JSegment(stringResource(R.string.agents_todo_calendar_mode_month)),
                                JSegment(stringResource(R.string.agents_todo_calendar_mode_year)),
                            ),
                            selected = level.ordinal,
                            onSelect = { onLevel(CalendarLevel.entries[it]) },
                            modifier = Modifier.testTag("todo-calendar-mode"),
                        )
                    }
                }
                CalendarOptionsButton(
                    showDone = showDone,
                    onShowDone = onShowDone,
                    showDeviceEvents = showDeviceEvents,
                    onShowDeviceEvents = onShowDeviceEvents,
                )
            },
            modifier = Modifier.fillMaxWidth(),
        ) { measurables, constraints ->
            val loose = constraints.copy(minWidth = 0, minHeight = 0)
            val (a, b, o) = measurables.map { it.measure(loose) }
            val width = constraints.maxWidth
            val space = gap.roundToPx()
            val middleGap = if (b.width > 0) space else 0
            if (a.width + b.width + o.width + space + middleGap <= width) {
                val height = maxOf(a.height, b.height, o.height)
                layout(width, height) {
                    a.placeRelative(0, (height - a.height) / 2)
                    if (b.width > 0) {
                        b.placeRelative(width - o.width - middleGap - b.width, (height - b.height) / 2)
                    }
                    o.placeRelative(width - o.width, (height - o.height) / 2)
                }
            } else {
                val top = maxOf(a.height, o.height)
                val below = top + lineGap.roundToPx()
                layout(width, if (b.height > 0) below + b.height else top) {
                    a.placeRelative(0, (top - a.height) / 2)
                    o.placeRelative(width - o.width, (top - o.height) / 2)
                    if (b.height > 0) b.placeRelative(0, below)
                }
            }
        }
    }
}

@Composable
private fun DayLevelMenuButton(level: CalendarLevel, onSelect: (CalendarLevel) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val label = stringResource(
        if (level == CalendarLevel.Week) R.string.agents_todo_calendar_day_level_multi
        else R.string.agents_todo_calendar_day_level_single,
    )
    Box {
        JTextButton(
            text = label,
            onClick = { open = true },
            icon = PersonaIcons.expand,
            modifier = Modifier.testTag("todo-calendar-day-level"),
        )
        JMenu(
            expanded = open,
            onDismiss = { open = false },
            actions = listOf(
                JAction(
                    label = stringResource(R.string.agents_todo_calendar_day_level_single),
                    checked = level == CalendarLevel.Day,
                ) {
                    open = false
                    onSelect(CalendarLevel.Day)
                },
                JAction(
                    label = stringResource(R.string.agents_todo_calendar_day_level_multi),
                    checked = level == CalendarLevel.Week,
                ) {
                    open = false
                    onSelect(CalendarLevel.Week)
                },
            ),
        )
    }
}

@Composable
private fun MonthStyleMenuButton(style: CalendarMonthStyle, onSelect: (CalendarMonthStyle) -> Unit) {
    var open by remember { mutableStateOf(false) }
    val label = stringResource(
        when (style) {
            CalendarMonthStyle.Stacked -> R.string.agents_todo_calendar_month_style_stacked
            CalendarMonthStyle.Compact -> R.string.agents_todo_calendar_month_style_compact
            CalendarMonthStyle.List -> R.string.agents_todo_calendar_month_style_list
        },
    )
    Box {
        JTextButton(
            text = label,
            onClick = { open = true },
            icon = PersonaIcons.expand,
            modifier = Modifier.testTag("todo-calendar-month-style"),
        )
        JMenu(
            expanded = open,
            onDismiss = { open = false },
            actions = listOf(
                JAction(
                    label = stringResource(R.string.agents_todo_calendar_month_style_stacked),
                    checked = style == CalendarMonthStyle.Stacked,
                ) {
                    open = false
                    onSelect(CalendarMonthStyle.Stacked)
                },
                JAction(
                    label = stringResource(R.string.agents_todo_calendar_month_style_compact),
                    checked = style == CalendarMonthStyle.Compact,
                ) {
                    open = false
                    onSelect(CalendarMonthStyle.Compact)
                },
                JAction(
                    label = stringResource(R.string.agents_todo_calendar_month_style_list),
                    checked = style == CalendarMonthStyle.List,
                ) {
                    open = false
                    onSelect(CalendarMonthStyle.List)
                },
            ),
        )
    }
}

@Composable
private fun CalendarOptionsButton(
    showDone: Boolean,
    onShowDone: (Boolean) -> Unit,
    showDeviceEvents: Boolean = false,
    onShowDeviceEvents: ((Boolean) -> Unit)? = null,
) {
    var open by remember { mutableStateOf(false) }
    val actions = buildList {
        add(
            JAction(stringResource(R.string.agents_todo_calendar_show_done), checked = showDone) {
                open = false
                onShowDone(!showDone)
            },
        )
        if (onShowDeviceEvents != null) {
            add(
                JAction(stringResource(R.string.agents_todo_calendar_show_device_events), checked = showDeviceEvents) {
                    open = false
                    onShowDeviceEvents(!showDeviceEvents)
                },
            )
        }
    }
    Box {
        JIconButton(
            icon = PersonaIcons.more,
            contentDescription = stringResource(R.string.agents_todo_calendar_options),
            onClick = { open = true },
            modifier = Modifier.testTag("todo-calendar-options"),
        )
        JMenu(
            expanded = open,
            onDismiss = { open = false },
            actions = actions,
        )
    }
}

/** Where a new to-do made on the calendar is due (#4200): at [time] on [day], or all day there when it is null. */
internal data class CalendarSlot(val day: LocalDate, val time: LocalTime?) {
    /** Kept across a configuration change: "2026-11-12", or "2026-11-12T14:30". */
    fun saved(): String = time?.let { day.atTime(it).toString() } ?: day.toString()

    companion object {
        fun parse(saved: String): CalendarSlot =
            if ('T' in saved) LocalDateTime.parse(saved).let { CalendarSlot(it.toLocalDate(), it.toLocalTime()) }
            else CalendarSlot(LocalDate.parse(saved), null)
    }
}

/**
 * The reworked to-dos calendar (#19237, iOS #18857):
 * - Hierarchy navigation (Year -> Month -> Day / Multi-Day) with phone Back header and tablet segmented bar.
 * - Vertically scrolling Year (3x4 months) and Month (Stacked, Compact, List) with Simplified Chinese lunar dates.
 * - Finger-following horizontal pager for Day, Multi-Day / Week, and Week Strip with 32dp left/right edge-back safety.
 * - Half-hour timeline with overlap folding, 2-column All Day row, hold-to-add, pinch zoom, tick + Undo, and 24:00 room.
 */
@Composable
internal fun TodoCalendar(
    level: CalendarLevel,
    onLevel: (CalendarLevel) -> Unit,
    dayLevel: CalendarLevel,
    monthStyle: CalendarMonthStyle,
    hourHeightDp: Float,
    onHourHeightChange: (Float) -> Unit,
    anchor: LocalDate,
    onAnchor: (LocalDate) -> Unit,
    todos: List<Todo>,
    sessionLookup: (SessionKey) -> Session?,
    showDone: Boolean,
    now: Instant,
    onOpenTodo: (String) -> Unit,
    bottomPadding: Dp,
    modifier: Modifier = Modifier,
    showDeviceEvents: Boolean = false,
    onToggleDone: ((String, Boolean) -> Unit)? = null,
    onMove: ((String, TodoDue) -> Unit)? = null,
    onAdd: ((CalendarSlot) -> Unit)? = null,
) {
    val context = LocalContext.current
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    val first = remember(locale) { weekStart(locale) }
    val today = now.atZone(zone).toLocalDate()
    val zoom = rememberCalendarZoomState()

    var monthInSight by remember(anchor) { mutableStateOf(YearMonth.from(anchor)) }
    var refocus by remember { mutableIntStateOf(0) }
    var stepNonce by remember { mutableIntStateOf(0) }
    var pageHeld by remember { mutableStateOf(false) }
    var sharedScrollMinutes by remember { mutableStateOf<Float?>(null) }
    var picked by rememberSaveable { mutableStateOf<String?>(null) }
    var rescheduling by rememberSaveable { mutableStateOf<String?>(null) }
    var shownDeviceEvent by remember { mutableStateOf<DeviceCalendarEvent?>(null) }
    var deviceEvents by remember { mutableStateOf<List<DeviceCalendarEvent>>(emptyList()) }
    var deviceEventsRevision by remember { mutableIntStateOf(0) }
    val reschedule: ((String) -> Unit)? = if (onMove != null) { id -> rescheduling = id } else null

    val injectedSource = LocalDeviceCalendarEventSource.current
    val eventSource = injectedSource ?: remember(context) { AndroidDeviceCalendarEventSource(context) }
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    DisposableEffect(lifecycle, showDeviceEvents) {
        if (!showDeviceEvents) return@DisposableEffect onDispose {}
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) deviceEventsRevision++
        }
        lifecycle.addObserver(observer)
        onDispose { lifecycle.removeObserver(observer) }
    }
    DisposableEffect(context, showDeviceEvents, level, injectedSource) {
        if (!showDeviceEvents || level == CalendarLevel.Year || injectedSource != null || !hasReadCalendarPermission(context)) {
            return@DisposableEffect onDispose {}
        }
        val resolver = context.applicationContext.contentResolver
        val observer = object : ContentObserver(Handler(Looper.getMainLooper())) {
            override fun onChange(selfChange: Boolean) {
                deviceEventsRevision++
            }
        }
        val registered = try {
            resolver.registerContentObserver(CalendarContract.Events.CONTENT_URI, true, observer)
            true
        } catch (_: SecurityException) {
            false
        } catch (_: RuntimeException) {
            false
        }
        onDispose {
            if (registered) {
                try {
                    resolver.unregisterContentObserver(observer)
                } catch (_: RuntimeException) {
                    // Best-effort cleanup.
                }
            }
        }
    }

    val rangeStart: LocalDate
    val rangeUntil: LocalDate
    when (level) {
        CalendarLevel.Year -> {
            rangeStart = LocalDate.of(anchor.year - 2, 1, 1)
            rangeUntil = LocalDate.of(anchor.year + 3, 1, 1)
        }
        CalendarLevel.Month -> {
            val base = YearMonth.from(anchor)
            rangeStart = base.minusMonths(13).atDay(1)
            rangeUntil = base.plusMonths(14).atDay(1)
        }
        CalendarLevel.Day, CalendarLevel.Week -> {
            rangeStart = anchor.minusDays(14)
            rangeUntil = anchor.plusDays(21)
        }
    }
    val entries = remember(todos, sessionLookup, showDone, rangeStart, rangeUntil, now) {
        calendarEntries(todos, sessionLookup, showDone, rangeStart, rangeUntil, now, zone)
    }
    LaunchedEffect(showDeviceEvents, level, rangeStart, rangeUntil, deviceEventsRevision, eventSource, zone) {
        if (!showDeviceEvents || level == CalendarLevel.Year) {
            deviceEvents = emptyList()
            return@LaunchedEffect
        }
        deviceEvents = eventSource.loadEvents(rangeStart, rangeUntil, zone)
    }
    val deviceEventsByDay = remember(deviceEvents, rangeStart, rangeUntil, zone) {
        indexDeviceEventsByDay(deviceEvents, rangeStart, rangeUntil, zone)
    }

    LaunchedEffect(level) {
        if (level != CalendarLevel.Month) picked = null
        pageHeld = false
    }

    fun goUp() {
        val up = level.up ?: return
        zoom.zoomUp()
        if (level == CalendarLevel.Month) {
            onAnchor(monthInSight.atDay(anchor.dayOfMonth.coerceAtMost(monthInSight.lengthOfMonth())))
        }
        onLevel(up)
    }

    fun zoomDown(targetLevel: CalendarLevel, targetDay: LocalDate, pivot: TransformOrigin) {
        zoom.zoomDown(pivot)
        onAnchor(targetDay)
        onLevel(targetLevel)
    }

    BoxWithConstraints(modifier) {
        val wide = maxWidth >= CalendarTokens.wide
        val compact = !wide
        Column(Modifier.fillMaxSize()) {
            CalendarHeader(
                level = level,
                anchor = anchor,
                monthInSight = monthInSight,
                firstDay = first,
                wide = wide,
                locale = locale,
                onUp = ::goUp,
                onToday = {
                    sharedScrollMinutes = null
                    onAnchor(today)
                    monthInSight = YearMonth.from(today)
                    refocus++
                },
                onStep = { delta ->
                    zoom.fade()
                    val stepBase = if (level == CalendarLevel.Month) {
                        monthInSight.atDay(anchor.dayOfMonth.coerceAtMost(monthInSight.lengthOfMonth()))
                    } else {
                        anchor
                    }
                    val nextAnchor = stepLevelAnchor(stepBase, level, delta, compact = compact)
                    onAnchor(nextAnchor)
                    if (level == CalendarLevel.Month) {
                        monthInSight = YearMonth.from(nextAnchor)
                        stepNonce++
                    }
                },
            )
            Box(Modifier.weight(1f).fillMaxWidth()) {
                TodoCalendarZoomContainer(level = level, zoom = zoom, modifier = Modifier.fillMaxSize()) { shownLevel ->
                    when (shownLevel) {
                        CalendarLevel.Year -> TodoCalendarYear(
                            anchor = anchor,
                            today = today,
                            firstDay = first,
                            entriesByDay = entries,
                            refocus = refocus,
                            onPickMonth = { ym, pivot ->
                                val day = if (ym == YearMonth.from(today)) today else ym.atDay(1)
                                monthInSight = ym
                                zoomDown(CalendarLevel.Month, day, pivot)
                            },
                        )

                        CalendarLevel.Month -> TodoCalendarMonth(
                            anchor = anchor,
                            today = today,
                            now = now,
                            firstDay = first,
                            style = monthStyle,
                            wide = wide,
                            refocus = refocus,
                            stepNonce = stepNonce,
                            entriesByDay = entries,
                            deviceEventsByDay = deviceEventsByDay,
                            onMonthInSight = { monthInSight = it },
                            onPickDay = { day, pivot ->
                                if (wide) {
                                    zoomDown(dayLevel, day, pivot)
                                } else {
                                    picked = day.toString()
                                }
                            },
                            onSelectListDay = { day ->
                                onAnchor(day)
                                monthInSight = YearMonth.from(day)
                            },
                            onOpenTodo = onOpenTodo,
                            onOpenDeviceEvent = { shownDeviceEvent = it },
                            onToggleDone = onToggleDone,
                            onShowDay = { day ->
                                zoomDown(dayLevel, day, TransformOrigin.Center)
                            },
                            onMove = onMove,
                            onReschedule = reschedule,
                        )

                        CalendarLevel.Day -> Column(Modifier.fillMaxSize()) {
                            TodoCalendarWeekStrip(
                                anchor = anchor,
                                firstDay = first,
                                shownDays = listOf(anchor),
                                today = today,
                                entries = entries,
                                deviceEvents = deviceEventsByDay,
                                onPick = onAnchor,
                                onTurnWeek = { delta -> onAnchor(anchor.plusWeeks(delta.toLong())) },
                            )
                            CalendarDateLine(
                                day = anchor,
                                locale = locale,
                                zone = zone,
                                modifier = Modifier.fillMaxWidth(),
                                tag = if (wide) "todo-calendar-date-line" else "todo-calendar-title",
                            )
                            TodoCalendarPager(
                                enabled = !pageHeld,
                                onTurn = { delta -> onAnchor(stepLevelAnchor(anchor, CalendarLevel.Day, delta)) },
                                pageKey = anchor,
                                modifier = Modifier.weight(1f).fillMaxWidth(),
                            ) { offset ->
                                val pageDay = anchor.plusDays(offset.toLong())
                                key(pageDay) {
                                    TodoCalendarTimeline(
                                        days = listOf(pageDay),
                                        entries = entries,
                                        deviceEvents = deviceEventsByDay,
                                        narrow = false,
                                        showsDayHeader = false,
                                        today = today,
                                        now = now,
                                        baseHourHeightDp = hourHeightDp,
                                        onBaseHourHeightChange = onHourHeightChange,
                                        onOpen = onOpenTodo,
                                        onOpenDeviceEvent = { shownDeviceEvent = it },
                                        onPickDay = onAnchor,
                                        onToggleDone = onToggleDone,
                                        onAdd = onAdd,
                                        onMove = onMove,
                                        onReschedule = reschedule,
                                        onHoldPage = if (offset == 0) {
                                            { pageHeld = it }
                                        } else null,
                                        refocus = if (offset == 0) refocus else 0,
                                        sharedScrollMinutes = sharedScrollMinutes,
                                        isCurrentPage = offset == 0,
                                        onScrollMinutesChange = { sharedScrollMinutes = it },
                                    )
                                }
                            }
                        }

                        CalendarLevel.Week -> Column(Modifier.fillMaxSize()) {
                            if (compact) {
                                TodoCalendarWeekStrip(
                                    anchor = anchor,
                                    firstDay = first,
                                    shownDays = calendarLevelDays(CalendarLevel.Week, anchor, first, compact = true),
                                    today = today,
                                    entries = entries,
                                    deviceEvents = deviceEventsByDay,
                                    onPick = onAnchor,
                                    onTurnWeek = { delta -> onAnchor(anchor.plusWeeks(delta.toLong())) },
                                )
                            }
                            TodoCalendarPager(
                                enabled = !pageHeld,
                                onTurn = { delta -> onAnchor(stepLevelAnchor(anchor, CalendarLevel.Week, delta, compact = compact)) },
                                pageKey = if (compact) anchor else calendarLevelDays(CalendarLevel.Week, anchor, first, compact = false).first(),
                                modifier = Modifier.weight(1f).fillMaxWidth(),
                            ) { offset ->
                                val pageAnchor = stepLevelAnchor(anchor, CalendarLevel.Week, offset, compact = compact)
                                val pageDays = calendarLevelDays(CalendarLevel.Week, pageAnchor, first, compact = compact)
                                key(pageDays.first()) {
                                    TodoCalendarTimeline(
                                        days = pageDays,
                                        entries = entries,
                                        deviceEvents = deviceEventsByDay,
                                        narrow = pageDays.size > 1,
                                        showsDayHeader = true,
                                        today = today,
                                        now = now,
                                        baseHourHeightDp = hourHeightDp,
                                        onBaseHourHeightChange = onHourHeightChange,
                                        onOpen = onOpenTodo,
                                        onOpenDeviceEvent = { shownDeviceEvent = it },
                                        onPickDay = { day ->
                                            zoom.fade()
                                            onAnchor(day)
                                            onLevel(CalendarLevel.Day)
                                        },
                                        onToggleDone = onToggleDone,
                                        onAdd = onAdd,
                                        onMove = onMove,
                                        onReschedule = reschedule,
                                        onHoldPage = if (offset == 0) {
                                            { pageHeld = it }
                                        } else null,
                                        refocus = if (offset == 0) refocus else 0,
                                        sharedScrollMinutes = sharedScrollMinutes,
                                        isCurrentPage = offset == 0,
                                        onScrollMinutesChange = { sharedScrollMinutes = it },
                                    )
                                }
                            }
                        }
                    }
                }
            }
            Spacer(Modifier.height(bottomPadding))
        }
    }

    picked?.let { LocalDate.parse(it) }?.let { day ->
        TodoCalendarDaySheet(
            day = day,
            entries = entries[day].orEmpty(),
            deviceEvents = deviceEventsByDay[day].orEmpty(),
            locale = locale,
            zone = zone,
            onDismiss = { picked = null },
            onOpen = { id ->
                picked = null
                onOpenTodo(id)
            },
            onOpenDeviceEvent = { event ->
                picked = null
                shownDeviceEvent = event
            },
            onToggleDone = onToggleDone,
            onReschedule = if (onMove != null) { id -> picked = null; rescheduling = id } else null,
            onShowDay = {
                picked = null
                zoomDown(dayLevel, day, TransformOrigin.Center)
            },
        )
    }
    shownDeviceEvent?.let { event ->
        DeviceCalendarEventSheet(
            event = event,
            locale = locale,
            zone = zone,
            onDismiss = { shownDeviceEvent = null },
        )
    }
    rescheduling?.let { id -> todos.firstOrNull { it.id == id } }?.let { todo ->
        TodoRescheduleSheet(
            todo = todo,
            zone = zone,
            locale = locale,
            onDismiss = { rescheduling = null },
            onSave = { due ->
                rescheduling = null
                onMove?.invoke(todo.id, due)
            },
        )
    }
}

/**
 * Period header row (#19237):
 * - Phone (<600dp): Back button to parent level ("‹ November" on Day/Multi-Day, "‹ 2026" on Month; none on Year) + Today.
 * - Tablet (>=600dp): Tappable period title (goes up a level) + Today + Previous / Next buttons.
 */
@Composable
private fun CalendarHeader(
    level: CalendarLevel,
    anchor: LocalDate,
    monthInSight: YearMonth,
    firstDay: java.time.DayOfWeek,
    wide: Boolean,
    locale: Locale,
    onUp: () -> Unit,
    onToday: () -> Unit,
    onStep: (Int) -> Unit,
) {
    val palette = PersonaTheme.palette
    val upLabel = remember(level, anchor, monthInSight, locale) {
        when (level.up) {
            CalendarLevel.Month -> DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMM"), locale).format(anchor)
            CalendarLevel.Year -> monthInSight.year.toString()
            else -> null
        }
    }
    Row(
        Modifier
            .fillMaxWidth()
            .padding(start = Tokens.Space.l, end = Tokens.Space.s, top = Tokens.Space.xs, bottom = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (!wide) {
            if (upLabel != null) {
                val backSpoken = stringResource(R.string.agents_todo_calendar_back_to, upLabel)
                Row(
                    Modifier
                        .clip(RoundedCornerShape(Tokens.Radius.control))
                        .clickable(onClick = onUp)
                        .clearAndSetSemantics {
                            contentDescription = backSpoken
                            role = Role.Button
                            testTag = "todo-calendar-up"
                            onClick { onUp(); true }
                        }
                        .padding(vertical = Tokens.Space.xs, horizontal = Tokens.Space.xxs),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                ) {
                    JIcon(PersonaIcons.back, null, size = Tokens.Size.markS, tint = palette.accent)
                    Text(
                        text = upLabel,
                        style = PersonaTheme.type.headline,
                        color = palette.accent,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Spacer(Modifier.weight(1f))
            JTextButton(
                text = stringResource(R.string.agents_todo_calendar_today),
                onClick = onToday,
                modifier = Modifier.testTag("todo-calendar-today"),
            )
        } else {
            val days = remember(level, anchor, firstDay) { calendarLevelDays(level, anchor, firstDay, compact = false) }
            val title = remember(level, days, anchor, monthInSight, locale) {
                calendarLevelTitle(level, days, anchor, monthInSight, locale)
            }
            val (previous, next) = when (level) {
                CalendarLevel.Day -> R.string.agents_todo_calendar_previous_day to R.string.agents_todo_calendar_next_day
                CalendarLevel.Week -> R.string.agents_todo_calendar_previous_week to R.string.agents_todo_calendar_next_week
                CalendarLevel.Month -> R.string.agents_todo_calendar_previous to R.string.agents_todo_calendar_next
                CalendarLevel.Year -> R.string.agents_todo_calendar_previous_year to R.string.agents_todo_calendar_next_year
            }
            if (level != CalendarLevel.Year) {
                Text(
                    text = title,
                    style = PersonaTheme.type.title,
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier
                        .weight(1f)
                        .clip(RoundedCornerShape(Tokens.Radius.control))
                        .clickable(onClick = onUp)
                        .semantics { heading() }
                        .testTag("todo-calendar-title"),
                )
            } else {
                Spacer(Modifier.weight(1f))
            }
            JTextButton(
                text = stringResource(R.string.agents_todo_calendar_today),
                onClick = onToday,
                modifier = Modifier.testTag("todo-calendar-today"),
            )
            JIconButton(PersonaIcons.back, stringResource(previous), { onStep(-1) })
            JIconButton(PersonaIcons.forward, stringResource(next), { onStep(1) })
        }
    }
}

private fun calendarLevelTitle(
    level: CalendarLevel,
    days: List<LocalDate>,
    anchor: LocalDate,
    monthInSight: YearMonth,
    locale: Locale,
): String = when (level) {
    CalendarLevel.Day -> DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMdEEE"), locale).format(anchor)
    CalendarLevel.Week -> {
        val zone = ZoneId.systemDefault()
        val millis = { day: LocalDate -> day.atTime(LocalTime.NOON).atZone(zone).toInstant().toEpochMilli() }
        DateIntervalFormat.getInstance("MMMd", locale)
            .format(DateInterval(millis(days.first()), millis(days.last())), StringBuffer(), FieldPosition(0)).toString()
    }
    CalendarLevel.Month -> DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMM"), locale)
        .format(monthInSight)
    CalendarLevel.Year -> anchor.year.toString()
}

/** Where a laid-out part is, for gestures to read (never drawn, so not state). */
internal class Placed { var coordinates: LayoutCoordinates? = null }

/** A to-do being carried (#2045): which, where in its chip it was picked up, the chip's size, and the finger in viewport coordinates. */
@Stable
internal class CalendarDrag(val entry: CalendarEntry, val grab: Offset, val size: IntSize, finger: Offset) {
    var finger by mutableStateOf(finger)
}

/** What a to-do drawn in a day does when it is picked up, carried and let go: from its chip's coordinates and a point in them. */
internal class EntryMoves(
    val lift: (CalendarEntry, LayoutCoordinates, Offset) -> Unit,
    val carry: (LayoutCoordinates, Offset) -> Unit,
    val drop: () -> Unit,
    val cancel: (String?) -> Unit,
)

/** The carried to-do under the finger, its chip or block lifted off the page, and above it where it would land. */
@Composable
internal fun CalendarDragGhost(drag: CalendarDrag, landingWords: String?) {
    val palette = PersonaTheme.palette
    val density = LocalDensity.current
    val gap = Tokens.Space.xs
    val chip = RoundedCornerShape(CalendarTokens.chipRadius)
    val label = RoundedCornerShape(Tokens.Radius.control)
    Layout(
        content = {
            Row(
                Modifier
                    .size(with(density) { drag.size.width.toDp() }, with(density) { drag.size.height.toDp() })
                    .clip(chip)
                    .background(palette.surfaceOpaque)
                    .border(CalendarTokens.liftLine, palette.accent, chip)
                    .testTag("todo-calendar-dragging"),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(Modifier.width(CalendarTokens.edge).fillMaxHeight().background(palette.entryColors(drag.entry).dot))
                Text(
                    drag.entry.title,
                    style = PersonaTheme.type.micro,
                    color = if (drag.entry.overdue) palette.danger.text else palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(start = Tokens.Space.xs, end = Tokens.Space.xxs),
                )
            }
            if (landingWords != null) {
                Text(
                    landingWords,
                    style = PersonaTheme.type.caption,
                    color = palette.ink,
                    maxLines = 1,
                    modifier = Modifier
                        .clip(label)
                        .background(palette.surfaceOpaque)
                        .border(CalendarTokens.liftLine, palette.line, label)
                        .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs)
                        .testTag("todo-calendar-landing"),
                )
            }
        },
        modifier = Modifier.fillMaxSize(),
    ) { measurables, constraints ->
        val loose = constraints.copy(minWidth = 0, minHeight = 0)
        val carried = measurables[0].measure(loose)
        val landing = measurables.getOrNull(1)?.measure(loose)
        layout(constraints.maxWidth, constraints.maxHeight) {
            val x = (drag.finger.x - drag.grab.x).roundToInt()
            val y = (drag.finger.y - drag.grab.y).roundToInt()
            carried.place(x, y)
            landing?.let {
                val left = (x + carried.width / 2 - it.width / 2).coerceIn(0, (constraints.maxWidth - it.width).coerceAtLeast(0))
                it.place(left, (y - gap.roundToPx() - it.height).coerceAtLeast(0))
            }
        }
    }
}

/** A to-do chip (used in multi-day All Day columns): state edge, title, long-press drag, and TalkBack actions. */
@Composable
internal fun EntryChip(
    entry: CalendarEntry,
    modifier: Modifier = Modifier,
    lifted: Boolean = false,
    moves: EntryMoves? = null,
    onOpen: (() -> Unit)? = null,
    onReschedule: (() -> Unit)? = null,
) {
    val palette = PersonaTheme.palette
    val placed = remember { Placed() }
    val current by rememberUpdatedState(entry)
    val handler by rememberUpdatedState(moves)
    val spoken = entrySpoken(entry)
    val changeDue = stringResource(R.string.agents_todo_calendar_change_due_action)
    Row(
        modifier
            .fillMaxWidth()
            .height(IntrinsicSize.Min)
            .then(
                if (onOpen == null) Modifier
                else Modifier.clickable(onClick = onOpen).clearAndSetSemantics {
                    contentDescription = spoken
                    role = Role.Button
                    testTag = "todo-calendar-entry-${entry.todoId}"
                    onClick { onOpen(); true }
                    if (onReschedule != null) customActions = listOf(CustomAccessibilityAction(changeDue) { onReschedule(); true })
                },
            )
            .then(
                if (moves == null) Modifier
                else Modifier.onGloballyPositioned { placed.coordinates = it }.pointerInput(entry.todoId) {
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
            .clip(RoundedCornerShape(CalendarTokens.chipRadius))
            .background(palette.sunken)
            .stableAlpha(
                when {
                    lifted -> CalendarTokens.liftedFade
                    entry.done -> CalendarTokens.doneFade
                    else -> 1f
                },
            ),
    ) {
        Box(Modifier.width(CalendarTokens.edge).fillMaxHeight().background(palette.entryColors(entry).dot))
        Text(
            entry.title,
            style = PersonaTheme.type.micro.copy(textDecoration = if (entry.done) TextDecoration.LineThrough else null),
            color = if (entry.overdue) palette.danger.text else palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.padding(start = Tokens.Space.xs, end = Tokens.Space.xxs, top = Tokens.Space.xxs, bottom = Tokens.Space.xxs),
        )
    }
}

/** What TalkBack reads for a to-do on the calendar: its title, its state and when. */
@Composable
internal fun entrySpoken(entry: CalendarEntry): String =
    listOf(entry.title, entry.restStatus?.label ?: entry.state.label, entryWhen(entry, LocalConfiguration.current.locales[0])).joinToString(", ")

/** When a to-do on the calendar is due: "All day", "18:00", or "Was due 11:30" once past. */
@Composable
internal fun entryWhen(entry: CalendarEntry, locale: Locale): String {
    val time = entry.time?.let { DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale).format(it) }
    return when {
        time == null -> stringResource(R.string.agents_todo_calendar_all_day)
        entry.overdue -> stringResource(R.string.agents_todo_was_due, time)
        else -> time
    }
}

/** "N without a due date · See list": back to the list; hidden when every open to-do has a due date. */
@Composable
internal fun TodoCalendarUndatedBar(todos: List<Todo>, onShowList: () -> Unit, modifier: Modifier = Modifier) {
    val count = remember(todos) { undatedCount(todos) }
    if (count == 0) return
    val palette = PersonaTheme.palette
    val line = palette.line
    Row(
        modifier
            .fillMaxWidth()
            .drawBehind { drawLine(line, Offset.Zero, Offset(size.width, 0f), Stroke.HairlineWidth) }
            .clickable(onClick = onShowList)
            .padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.m)
            .testTag("todo-calendar-undated"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s, Alignment.CenterHorizontally),
    ) {
        JIcon(PersonaIcons.todo, null, size = Tokens.Space.l, tint = palette.ink3)
        Text(
            pluralStringResource(R.plurals.agents_todo_calendar_undated, count, count),
            style = PersonaTheme.type.caption,
            color = palette.ink2,
            maxLines = 1,
        )
        Text(
            stringResource(R.string.agents_todo_calendar_see_list),
            style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.SemiBold),
            color = palette.accent,
            maxLines = 1,
        )
    }
}

/** A day's to-dos sheet on phone Month (Stacked / Compact): unfinished first, tick + Undo, Show Day, Change Due Date. */
@Composable
private fun TodoCalendarDaySheet(
    day: LocalDate,
    entries: List<CalendarEntry>,
    deviceEvents: List<DeviceCalendarEvent> = emptyList(),
    locale: Locale,
    zone: ZoneId = ZoneId.systemDefault(),
    onDismiss: () -> Unit,
    onOpen: (String) -> Unit,
    onOpenDeviceEvent: (DeviceCalendarEvent) -> Unit = {},
    onToggleDone: ((String, Boolean) -> Unit)? = null,
    onReschedule: ((String) -> Unit)? = null,
    onShowDay: (() -> Unit)? = null,
) {
    val title = remember(day, locale) {
        DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "MMMMdEEEE"), locale).format(day)
    }
    JSheet(onDismiss = onDismiss, title = title, scrollable = true) {
        Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.l).testTag("todo-calendar-day-sheet")) {
            if (onShowDay != null) {
                JTextButton(
                    stringResource(R.string.agents_todo_calendar_show_day),
                    onShowDay,
                    Modifier.align(Alignment.End).testTag("todo-calendar-show-day"),
                )
            }
            if (entries.isEmpty() && deviceEvents.isEmpty()) {
                Text(
                    stringResource(R.string.agents_todo_calendar_nothing_due),
                    style = PersonaTheme.type.body,
                    color = PersonaTheme.palette.ink3,
                    modifier = Modifier.padding(vertical = Tokens.Space.m),
                )
            }
            val ordered = remember(entries) { entries.sortedWith(CalendarDaySheetOrder) }
            for (e in ordered) {
                CalendarDayListRow(
                    entry = e,
                    locale = locale,
                    onToggleDone = onToggleDone?.let { toggle -> { toggle(e.todoId, !e.done) } },
                    onReschedule = onReschedule?.let { { it(e.todoId) } },
                    onOpen = { onOpen(e.todoId) },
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

/** TalkBack and Switch Access "Change Due Date…" sheet (#2045). */
@Composable
private fun TodoRescheduleSheet(todo: Todo, zone: ZoneId, locale: Locale, onSave: (TodoDue) -> Unit, onDismiss: () -> Unit) {
    val start = todo.due
    var allDay by rememberSaveable(todo.id) { mutableStateOf(start is TodoDue.Day) }
    var day by rememberSaveable(todo.id) {
        mutableStateOf(
            when (start) {
                is TodoDue.At -> start.at.atZone(zone).toLocalDate()
                is TodoDue.Day -> start.day
                null -> LocalDate.now(zone)
            }.toString(),
        )
    }
    var time by rememberSaveable(todo.id) {
        mutableStateOf(((start as? TodoDue.At)?.at?.atZone(zone)?.toLocalTime() ?: DefaultDueTime).toString())
    }
    var pickingDay by remember { mutableStateOf(false) }
    var pickingTime by remember { mutableStateOf(false) }
    val date = LocalDate.parse(day)
    val at = LocalTime.parse(time)
    val dayText = remember(date, locale) { DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMdEEE"), locale).format(date) }
    val timeText = remember(at, locale) { DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale).format(at) }
    val timeLabel = stringResource(R.string.agents_todo_calendar_time)
    JSheet(onDismiss = onDismiss, title = stringResource(R.string.agents_todo_calendar_change_due)) {
        Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.l).testTag("todo-calendar-reschedule")) {
            Text(
                todo.title,
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.padding(start = rowPadding, end = rowPadding, bottom = Tokens.Space.xs),
            )
            JRow(stringResource(R.string.agents_todo_calendar_date), value = dayText, onClick = { pickingDay = true })
            JSwitchRow(stringResource(R.string.agents_todo_calendar_all_day), allDay, { allDay = it })
            if (!allDay) JRow(timeLabel, value = timeText, onClick = { pickingTime = true })
            Row(Modifier.fillMaxWidth().padding(top = Tokens.Space.m), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                JButton(stringResource(R.string.agents_todo_cancel), onDismiss, Modifier.weight(1f), kind = JButtonKind.Secondary)
                JButton(
                    stringResource(R.string.agents_todo_save),
                    { onSave(if (allDay) TodoDue.Day(date) else TodoDue.At(date.atTime(at).atZone(zone).toInstant())) },
                    Modifier.weight(1f).testTag("todo-calendar-reschedule-save"),
                )
            }
        }
    }
    if (pickingDay) JDatePickerDialog(date, { day = it.toString(); pickingDay = false }, { pickingDay = false })
    if (pickingTime) JTimePickerDialog(at, { time = it.toString(); pickingTime = false }, { pickingTime = false }, title = timeLabel)
}

/** Quick Add sheet opened when releasing a hold-to-add on the axis or tapping "+". */
@Composable
internal fun TodoQuickAddSheet(
    slot: CalendarSlot,
    onAdd: suspend (String, TodoDue) -> Unit,
    onFailed: (Exception) -> Unit,
    onDismiss: () -> Unit,
) {
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    var title by rememberSaveable(slot) { mutableStateOf("") }
    var allDay by rememberSaveable(slot) { mutableStateOf(slot.time == null) }
    var day by rememberSaveable(slot) { mutableStateOf(slot.day.toString()) }
    var time by rememberSaveable(slot) { mutableStateOf((slot.time ?: LocalTime.of(CalendarMorning + 1, 0)).toString()) }
    var saving by remember { mutableStateOf(false) }
    var pickingDay by remember { mutableStateOf(false) }
    var pickingTime by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val focus = remember { FocusRequester() }
    val date = LocalDate.parse(day)
    val at = LocalTime.parse(time)
    val dayText = remember(date, locale) { DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "yMMMdEEE"), locale).format(date) }
    val timeText = remember(at, locale) { DateTimeFormatter.ofPattern(DateFormat.getBestDateTimePattern(locale, "HHmm"), locale).format(at) }
    val timeLabel = stringResource(R.string.agents_todo_calendar_time)
    val canAdd = title.isNotBlank() && !saving
    val add = {
        if (canAdd) {
            saving = true
            val due = if (allDay) TodoDue.Day(date) else TodoDue.At(date.atTime(at).atZone(zone).toInstant())
            scope.launch {
                try {
                    onAdd(title.trim(), due)
                    onDismiss()
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    saving = false
                    onFailed(e)
                }
            }
        }
    }
    LaunchedEffect(Unit) { focus.requestFocus() }
    JSheet(onDismiss = onDismiss, title = stringResource(R.string.agents_todo_new), dismissible = !saving) {
        Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.l).testTag("todo-calendar-new")) {
            JTextField(
                title,
                { title = it },
                modifier = Modifier.fillMaxWidth().padding(horizontal = rowPadding).focusRequester(focus).testTag("todo-calendar-new-title"),
                label = stringResource(R.string.agents_todo_title_label),
                placeholder = stringResource(R.string.agents_todo_title_placeholder),
                singleLine = true,
                enabled = !saving,
                keyboardOptions = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
                keyboardActions = KeyboardActions(onDone = { add() }),
            )
            Spacer(Modifier.height(Tokens.Space.s))
            JRow(stringResource(R.string.agents_todo_calendar_due), value = dayText, onClick = { pickingDay = true })
            JSwitchRow(stringResource(R.string.agents_todo_calendar_all_day), allDay, { allDay = it })
            if (!allDay) JRow(timeLabel, value = timeText, onClick = { pickingTime = true })
            Text(
                stringResource(R.string.agents_todo_calendar_add_hint),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink3,
                modifier = Modifier.padding(start = rowPadding, end = rowPadding, top = Tokens.Space.xs),
            )
            Row(Modifier.fillMaxWidth().padding(top = Tokens.Space.m), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                JButton(stringResource(R.string.agents_todo_cancel), onDismiss, Modifier.weight(1f), kind = JButtonKind.Secondary, enabled = !saving)
                JButton(
                    stringResource(R.string.agents_todo_calendar_add),
                    { add() },
                    Modifier.weight(1f).testTag("todo-calendar-new-add"),
                    enabled = canAdd,
                    loading = saving,
                )
            }
        }
    }
    if (pickingDay) JDatePickerDialog(date, { day = it.toString(); pickingDay = false }, { pickingDay = false })
    if (pickingTime) JTimePickerDialog(at, { time = it.toString(); pickingTime = false }, { pickingTime = false }, title = timeLabel)
}

/** An entry's colors, as the list draws its to-do: its state's, red once overdue. */
internal fun PersonaPalette.entryColors(entry: CalendarEntry): StatusColors = when {
    entry.overdue -> danger
    entry.state == TodoState.NeedsYou -> status(Status.NeedsYou)
    entry.state == TodoState.Unread -> status(Status.Unread)
    entry.state == TodoState.Working -> status(Status.Working)
    else -> status(Status.Idle)
}
