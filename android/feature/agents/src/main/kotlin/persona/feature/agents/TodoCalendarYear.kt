package persona.feature.agents

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.TransformOrigin
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.CalendarEntry
import persona.core.domain.tasks.isWeekend
import persona.core.domain.tasks.monthGrid
import persona.core.domain.tasks.yearWindow
import java.time.DayOfWeek
import java.time.LocalDate
import java.time.YearMonth
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale

private const val YearWindowRadius = 2
private const val YearGridColumns = 3

/**
 * Vertically scrollable Year view (#19237, iOS `TodoCalendarYear.swift`):
 * 3 columns x 4 months per year, today highlighted in a red disc, a dot under each day with open to-dos,
 * and the cyclic lunar year name underneath the year heading in Simplified Chinese.
 * Tapping any month opens Month view anchored to that month with a zoom pivot at its grid cell.
 */
@Composable
internal fun TodoCalendarYear(
    anchor: LocalDate,
    today: LocalDate,
    firstDay: DayOfWeek,
    entriesByDay: Map<LocalDate, List<CalendarEntry>>,
    refocus: Int,
    onPickMonth: (YearMonth, TransformOrigin) -> Unit,
    modifier: Modifier = Modifier,
) {
    val locale = LocalConfiguration.current.locales[0]
    val zone = ZoneId.systemDefault()
    var centerYear by remember { mutableIntStateOf(anchor.year) }
    val years = remember(centerYear) { yearWindow(centerYear, YearWindowRadius) }
    val initialIndex = remember { years.indexOf(anchor.year).coerceAtLeast(0) }
    val listState = rememberLazyListState(initialFirstVisibleItemIndex = initialIndex)
    var lastScrolledYear by remember { mutableIntStateOf(anchor.year) }
    var pendingYear by remember { mutableStateOf<Int?>(null) }
    var handledRefocus by remember { mutableIntStateOf(0) }
    var recenteredForRefocus by remember { mutableStateOf(false) }

    LaunchedEffect(anchor.year, years) {
        val target = pendingYear ?: anchor.year
        if (pendingYear == null && target == lastScrolledYear) return@LaunchedEffect
        val idx = years.indexOf(target)
        if (idx < 0) {
            pendingYear = target
            centerYear = target
        } else {
            val recentered = pendingYear != null
            pendingYear = null
            lastScrolledYear = target
            if (recentered) listState.scrollToItem(idx) else listState.animateScrollToItem(idx)
        }
    }

    LaunchedEffect(refocus, years) {
        if (refocus > handledRefocus) {
            val idx = years.indexOf(today.year)
            if (idx < 0) {
                recenteredForRefocus = true
                centerYear = today.year
            } else {
                handledRefocus = refocus
                pendingYear = null
                lastScrolledYear = today.year
                if (recenteredForRefocus) {
                    recenteredForRefocus = false
                    listState.scrollToItem(idx)
                } else {
                    listState.animateScrollToItem(idx)
                }
            }
        }
    }

    val openDays = remember(entriesByDay) {
        entriesByDay.mapNotNull { (day, list) ->
            val open = list.filter { !it.done }
            if (open.isEmpty()) null else day to open.any { it.overdue }
        }.toMap()
    }
    val openCountByMonth = remember(entriesByDay) {
        buildMap<YearMonth, Int> {
            for ((day, list) in entriesByDay) {
                val count = list.count { !it.done }
                if (count > 0) {
                    val ym = YearMonth.from(day)
                    put(ym, (get(ym) ?: 0) + count)
                }
            }
        }
    }

    LazyColumn(
        state = listState,
        modifier = modifier.fillMaxSize().testTag("todo-calendar-year"),
        contentPadding = PaddingValues(horizontal = Tokens.Space.l, vertical = Tokens.Space.s),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xl),
    ) {
        items(years, key = { it }) { year ->
            YearBlock(
                year = year,
                today = today,
                firstDay = firstDay,
                locale = locale,
                zone = zone,
                openDays = openDays,
                openCountByMonth = openCountByMonth,
                onPickMonth = onPickMonth,
            )
        }
    }
}

@Composable
private fun YearBlock(
    year: Int,
    today: LocalDate,
    firstDay: DayOfWeek,
    locale: Locale,
    zone: ZoneId,
    openDays: Map<LocalDate, Boolean>,
    openCountByMonth: Map<YearMonth, Int>,
    onPickMonth: (YearMonth, TransformOrigin) -> Unit,
) {
    val palette = PersonaTheme.palette
    val isCurrentYear = year == today.year
    val lunarYear = remember(year, locale, zone) { TodoCalendarLunar.yearLabel(year, locale, zone) }

    Column(
        Modifier.fillMaxWidth().testTag("todo-calendar-year-$year"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Column(
            Modifier.fillMaxWidth().semantics(mergeDescendants = true) { heading() },
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.flush),
        ) {
            Text(
                text = year.toString(),
                style = PersonaTheme.type.largeTitle,
                color = if (isCurrentYear) palette.danger.dot else palette.ink,
                maxLines = 1,
            )
            if (lunarYear != null) {
                Text(
                    text = lunarYear,
                    style = PersonaTheme.type.caption,
                    color = palette.ink3,
                    maxLines = 1,
                    modifier = Modifier.testTag("todo-calendar-year-lunar-$year"),
                )
            }
        }
        Box(Modifier.fillMaxWidth().height(Tokens.Size.hairline).background(palette.line))
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            for (row in 0 until 4) {
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    verticalAlignment = Alignment.Top,
                ) {
                    for (col in 0 until YearGridColumns) {
                        val monthNum = row * YearGridColumns + col + 1
                        val ym = YearMonth.of(year, monthNum)
                        val pivot = TransformOrigin(
                            pivotFractionX = (col + 0.5f) / YearGridColumns,
                            pivotFractionY = (row + 0.6f) / 4.5f,
                        )
                        MiniMonthGrid(
                            ym = ym,
                            today = today,
                            firstDay = firstDay,
                            locale = locale,
                            openDays = openDays,
                            openCount = openCountByMonth[ym] ?: 0,
                            onPick = { onPickMonth(ym, pivot) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun MiniMonthGrid(
    ym: YearMonth,
    today: LocalDate,
    firstDay: DayOfWeek,
    locale: Locale,
    openDays: Map<LocalDate, Boolean>,
    openCount: Int,
    onPick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val res = agentResources()
    val grid = remember(ym, firstDay) { monthGrid(ym, firstDay) }
    val monthShort = remember(ym, locale) { DateTimeFormatter.ofPattern("MMM", locale).format(ym) }
    val monthFull = remember(ym, locale) { DateTimeFormatter.ofPattern("yMMMM", locale).format(ym) }
    val isCurrentMonth = ym == YearMonth.from(today)
    val rows = (grid.lead + grid.days.size + 6) / 7
    val spoken = remember(monthFull, openCount) {
        if (openCount > 0) "$monthFull, ${res.getQuantityString(R.plurals.agents_todo_calendar_open, openCount, openCount)}"
        else monthFull
    }

    Column(
        modifier
            .clip(RoundedCornerShape(Tokens.Radius.badge))
            .clickable(onClick = onPick)
            .clearAndSetSemantics {
                contentDescription = spoken
                role = Role.Button
                testTag = "todo-calendar-year-month-$ym"
                onClick { onPick(); true }
            }
            .padding(vertical = Tokens.Space.xxs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Text(
            text = monthShort,
            style = PersonaTheme.type.labelSmall.copy(fontWeight = FontWeight.SemiBold),
            color = if (isCurrentMonth) palette.danger.dot else palette.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            for (r in 0 until rows) {
                Row(Modifier.fillMaxWidth()) {
                    for (c in 0 until 7) {
                        val idx = r * 7 + c - grid.lead
                        val day = grid.days.getOrNull(idx)
                        if (day == null) {
                            Spacer(Modifier.weight(1f))
                        } else {
                            val isToday = day == today
                            val overdue = openDays[day]
                            Column(
                                Modifier.weight(1f),
                                horizontalAlignment = Alignment.CenterHorizontally,
                                verticalArrangement = Arrangement.spacedBy(Tokens.Size.hairline),
                            ) {
                                Box(
                                    Modifier
                                        .size(Tokens.Size.markS)
                                        .clip(CircleShape)
                                        .then(if (isToday) Modifier.background(palette.danger.dot) else Modifier),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = day.dayOfMonth.toString(),
                                        style = if (isToday) PersonaTheme.type.micro.copy(fontWeight = FontWeight.Bold)
                                        else PersonaTheme.type.micro,
                                        color = when {
                                            isToday -> Tokens.Common.Light.onCountBadge
                                            isWeekend(day) -> palette.ink3
                                            else -> palette.ink
                                        },
                                        maxLines = 1,
                                        softWrap = false,
                                        textAlign = TextAlign.Center,
                                    )
                                }
                                if (overdue != null) {
                                    Box(
                                        Modifier
                                            .size(Tokens.Size.bar)
                                            .clip(CircleShape)
                                            .background(if (overdue) palette.danger.dot else palette.ink3),
                                    )
                                } else {
                                    Spacer(Modifier.size(Tokens.Size.bar))
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}
