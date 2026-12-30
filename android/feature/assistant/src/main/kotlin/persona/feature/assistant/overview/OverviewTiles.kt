package persona.feature.assistant.overview

import android.text.format.Formatter
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import java.time.Instant
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import persona.core.contracts.TokenFormat
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.feature.assistant.R
import persona.feature.assistant.proactive.phaseStatusWord
import persona.feature.assistant.proactive.rememberProactiveText
import persona.feature.assistant.proactive.runPhaseVisual

private enum class Tile(val title: Int, val icon: PhIcon, val hue: JHue) {
    Computers(R.string.assistant_morning_computers, PersonaIcons.machine, JHue.Blue),
    Tokens(R.string.assistant_morning_tokens, PersonaIcons.healthTrends, JHue.Indigo),
    Knowledge(R.string.assistant_morning_knowledge, PersonaIcons.knowledge, JHue.Teal),
    Calendar(R.string.assistant_morning_calendar, PersonaIcons.calendarView, JHue.Orange),
}

@Composable
internal fun OverviewTiles(morning: OverviewMorning, now: ZonedDateTime, actions: OverviewActions) {
    val meeting = nextMeeting(morning.agenda, now.toInstant())
    val tiles = Tile.entries.filter { it != Tile.Knowledge || morning.showKnowledge }
    BoxWithConstraints(Modifier.fillMaxWidth().testTag("overview-tiles")) {
        val columns = if (maxWidth >= Tokens.Size.box300 * LocalDensity.current.fontScale) 2 else 1
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
            for (row in tiles.chunked(columns)) {
                Row(Modifier.fillMaxWidth().height(IntrinsicSize.Max), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                    row.forEach { tile ->
                        val onOpen = when (tile) {
                            Tile.Computers -> actions.onOpenComputers
                            Tile.Tokens -> actions.onOpenTokens
                            Tile.Knowledge -> actions.onOpenKnowledge
                            Tile.Calendar -> calendarAction(meeting, now, actions)
                        }
                        MorningTile(tile, onOpen, Modifier.weight(1f).fillMaxHeight()) {
                            when (tile) {
                                Tile.Computers -> Computers(morning.computers)
                                Tile.Tokens -> TokensToday(morning)
                                Tile.Knowledge -> Knowledge(morning)
                                Tile.Calendar -> Calendar(meeting, morning.calendarStatus, now)
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun MorningTile(tile: Tile, onOpen: () -> Unit, modifier: Modifier, content: @Composable ColumnScope.() -> Unit) {
    val palette = PersonaTheme.palette
    val tone = palette.hue(tile.hue)
    JCard(
        modifier.clip(PersonaTheme.shapes.cardShape).background(palette.surfaceOpaque).testTag("overview-tile-${tile.name}"),
        onClick = onOpen, padding = Tokens.Space.m,
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Box(Modifier.size(Tokens.Size.wellXS).background(tone.tint, PersonaTheme.shapes.controlShape), Alignment.Center) {
                JIcon(tile.icon, size = Tokens.Size.iconXS, tint = tone.text)
            }
            Text(stringResource(tile.title), Modifier.weight(1f), style = PersonaTheme.type.label, color = palette.ink2,
                maxLines = 2, overflow = TextOverflow.Ellipsis)
            JIcon(PersonaIcons.disclosure, size = Tokens.Size.markXS, tint = palette.ink3)
        }
        Spacer(Modifier.height(Tokens.Space.m))
        content()
    }
}

@Composable
private fun Metric(value: String, label: String? = null) {
    Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Text(value, Modifier.alignByBaseline(), color = PersonaTheme.palette.ink, style = PersonaTheme.type.title,
            maxLines = 1, overflow = TextOverflow.Ellipsis)
        if (label != null) Text(label, Modifier.alignByBaseline(), style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
private fun TileDetail(text: String) {
    Text(text, Modifier.padding(top = Tokens.Space.xs), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
        maxLines = 2, overflow = TextOverflow.Ellipsis)
}

@Composable
private fun Computers(data: ComputerSummary) {
    if (data.total == 0) {
        TileDetail(stringResource(R.string.assistant_morning_no_computers))
        return
    }
    Metric(stringResource(R.string.assistant_morning_ratio, data.online, data.total), stringResource(R.string.assistant_morning_online))
    if (data.cpu != null || data.memory != null) {
        val unavailable = stringResource(R.string.assistant_morning_missing)
        val locale = currentLocale
        fun percent(n: Double?) = n?.let { LocalizedFormats.percent(it / 100.0, locale) } ?: unavailable
        TileDetail(stringResource(R.string.assistant_morning_resources, percent(data.cpu), percent(data.memory)))
    }
    data.offline?.let { TileDetail(stringResource(R.string.assistant_morning_offline, it.displayName)) }
}

@Composable
private fun TokensToday(morning: OverviewMorning) {
    val days = morning.days
    val today = days?.lastOrNull()
    Metric(today?.let { TokenFormat.count(it.total) } ?: stringResource(R.string.assistant_morning_missing))
    if (days != null && days.size > 1) {
        JSparkline(JSpark(days.map { it.total.toDouble() }, hue = Tile.Tokens.hue, fill = true),
            Modifier.fillMaxWidth().padding(top = Tokens.Space.xs).height(SparkSize.height))
    } else if (today != null) {
        TileDetail(stringResource(R.string.assistant_morning_requests, today.requests))
    }
}

@Composable
private fun Knowledge(morning: OverviewMorning) {
    val data = morning.knowledge
    val total = data?.total
    if (total == null) {
        TileDetail(stringResource(if (data == null) R.string.assistant_morning_missing else R.string.assistant_morning_counting))
        return
    }
    Metric(LocalizedFormats.number(total, currentLocale), stringResource(R.string.assistant_morning_entries))
    val documents = data.documents
    val projects = data.projects
    if (documents != null && projects != null) {
        TileDetail(stringResource(R.string.assistant_morning_knowledge_details, documents, projects))
    } else {
        data.bytes?.let { TileDetail(Formatter.formatShortFileSize(LocalContext.current, it)) }
    }
}

@Composable
private fun timeText(at: Instant?, now: ZonedDateTime): String =
    if (at == null) stringResource(R.string.assistant_morning_all_day)
    else DateTimeFormatter.ofLocalizedTime(FormatStyle.SHORT).withLocale(currentLocale).format(at.atZone(now.zone))

@Composable
private fun Calendar(next: AgendaItem?, status: CalendarStatus, now: ZonedDateTime) {
    if (next == null) {
        TileDetail(stringResource(when (status) {
            CalendarStatus.Checking -> R.string.assistant_morning_loading
            CalendarStatus.Unavailable -> R.string.assistant_morning_calendar_unavailable
            CalendarStatus.Synced -> R.string.assistant_morning_no_synced_events
            CalendarStatus.Incomplete -> R.string.assistant_morning_schedule_uncertain
            CalendarStatus.Ready -> R.string.assistant_morning_nothing_upcoming
        }))
    } else {
        val time = if (next.ongoing(now.toInstant())) stringResource(R.string.assistant_morning_now) else timeText(next.start, now)
        val synced = next.eventId != null && (status == CalendarStatus.Synced || status == CalendarStatus.Incomplete)
        Metric(time, if (synced) stringResource(R.string.assistant_morning_synced) else null)
        TileDetail(next.title)
        if (status == CalendarStatus.Incomplete) TileDetail(stringResource(R.string.assistant_morning_missing_dates))
        if (status == CalendarStatus.Unavailable) TileDetail(stringResource(R.string.assistant_morning_calendar_stale))
    }
}

/** A Today-only snapshot carries no detail ID. Show exactly the selected event without guessing a destination. */
@Composable
private fun calendarAction(event: AgendaItem?, now: ZonedDateTime, actions: OverviewActions): () -> Unit {
    if (event == null || event.eventId != null) return { actions.onOpenCalendar(event?.eventId) }
    var showing by remember(event) { mutableStateOf(false) }
    if (showing) {
        val format = DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT).withLocale(currentLocale)
        val span = listOfNotNull(event.start, event.end).joinToString(" – ") { format.format(it.atZone(now.zone)) }
        JDialog(onDismiss = { showing = false }, title = event.title, text = span,
            dismiss = stringResource(persona.core.designsystem.R.string.designsystem_close) to { showing = false })
    }
    return { showing = true }
}

internal fun LazyListScope.overviewAgenda(
    morning: OverviewMorning, now: ZonedDateTime, actions: OverviewActions,
) {
    val items = morning.agenda
    item("agenda-heading") {
        JSectionHeader(
            stringResource(R.string.assistant_morning_agenda), count = items.size.takeIf { it > 0 },
            trailing = stringResource(R.string.assistant_info_schedule), onClick = actions.onOpenSchedule,
            modifier = Modifier.heightIn(min = Tokens.MinTouch.android),
        ) {
            JIcon(PersonaIcons.disclosure, size = Tokens.Size.markXS, tint = PersonaTheme.palette.ink3)
        }
    }
    if (items.isEmpty() && !morning.dayFailed) item("agenda-clear") {
        val message = when {
            morning.checkingDay -> R.string.assistant_morning_loading
            morning.calendarStatus == CalendarStatus.Incomplete -> R.string.assistant_morning_missing_dates
            morning.calendarStatus == CalendarStatus.Synced -> R.string.assistant_morning_no_synced_agenda
            else -> R.string.assistant_morning_free
        }
        Text(stringResource(message), color = PersonaTheme.palette.ink2, style = PersonaTheme.type.callout,
            modifier = Modifier.padding(horizontal = Tokens.Space.xs))
    }
    itemsIndexed(items, key = { _, event -> event.key }) { index, event ->
        JGroupItem(GroupPosition.of(index, items.size), grouped = true) {
            AgendaRow(event, now, actions)
        }
    }
}

@Composable
private fun AgendaRow(event: AgendaItem, now: ZonedDateTime, actions: OverviewActions) {
    val palette = PersonaTheme.palette
    val running = event.ongoing(now.toInstant())
    val visual = event.phase?.let { runPhaseVisual(it, palette) }
    val icon = visual?.icon ?: when (event.kind) {
        AgendaKind.Meeting -> PersonaIcons.calendarView
        AgendaKind.Personal, AgendaKind.Task -> PersonaIcons.todo
        AgendaKind.Routine -> PersonaIcons.schedule
    }
    val status = when {
        event.phase != null -> phaseStatusWord(rememberProactiveText(), event.phase)
        running -> stringResource(R.string.assistant_morning_now)
        event.end != null -> timeText(event.end, now)
        else -> null
    }
    val open: () -> Unit = when (event.kind) {
        AgendaKind.Meeting -> calendarAction(event, now, actions)
        AgendaKind.Personal -> ({ actions.onOpenPersonalTodo(event.id) })
        AgendaKind.Task -> ({ actions.onOpenTodo(event.id) })
        AgendaKind.Routine -> ({ event.chat?.let(actions.onOpenAssistantChat) ?: actions.onOpenSchedule() })
    }
    JRow(Modifier.testTag(event.key), onClick = open) {
        val clockWidth = if (currentLocale.language == "en") Tokens.Size.box80 else Tokens.Size.box64
        Column(Modifier.width(clockWidth * LocalDensity.current.fontScale).padding(end = Tokens.Space.xs)) {
            Text(timeText(event.start, now), style = PersonaTheme.type.label, color = if (running) palette.accent else palette.ink2)
            status?.let { Text(it, style = PersonaTheme.type.caption, color = palette.ink2) }
        }
        JIcon(icon, size = Tokens.Size.iconXS, tint = visual?.tint ?: if (running) palette.accent else palette.ink3)
        Text(event.title, Modifier.weight(1f).padding(start = Tokens.Space.s), style = PersonaTheme.type.body,
            color = palette.ink, maxLines = 2, overflow = TextOverflow.Ellipsis)
    }
}
