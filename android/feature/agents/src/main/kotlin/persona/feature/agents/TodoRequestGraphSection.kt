package persona.feature.agents

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import kotlin.math.hypot
import kotlin.math.min
import persona.core.designsystem.JCard
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JTag
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.designsystem.foldToggle
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.GraphNodeState
import persona.core.domain.tasks.ROOT_NODE_KEY
import persona.core.domain.tasks.RequestGraphNode
import persona.core.domain.tasks.TodoRequestGraphModel
import persona.core.domain.tasks.nodeKey
import persona.core.domain.tasks.requestGraphLineage

/**
 * Interactive dependency topology DAG section for [TodoDetailScreen], aligned with Web `TodoRequestGraph.tsx`:
 * renders the parent request (`part_of`) and `after` prerequisite layers with solid/dashed rounded connectors,
 * highlights the current to-do and its lineage, and supports horizontal touch scrolling + node tap navigation.
 */
internal fun LazyListScope.todoRequestGraphSection(
    model: TodoRequestGraphModel?,
    currentTodoId: String,
    onOpenTodo: (String) -> Unit,
) {
    if (model == null) return
    item(key = "todo-request-graph") {
        TodoRequestGraphCard(
            model = model,
            currentTodoId = currentTodoId,
            onOpenTodo = onOpenTodo,
        )
    }
}

@Composable
private fun TodoRequestGraphCard(
    model: TodoRequestGraphModel,
    currentTodoId: String,
    onOpenTodo: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    var expanded by rememberSaveable(model.rootKey, currentTodoId) { mutableStateOf(true) }
    val hasRoot = model.rootTodo != null
    val focusKey = remember(model, currentTodoId) {
        if (model.rootTodo?.id == currentTodoId) ROOT_NODE_KEY else nodeKey(currentTodoId)
    }
    val lineage = remember(model, focusKey) { requestGraphLineage(model, focusKey) }

    val progressText = if (model.totalCount > 1) {
        stringResource(R.string.agents_todo_graph_progress, model.doneCount, model.totalCount)
    } else {
        pluralStringResource(R.plurals.agents_todo_graph_pieces, model.totalCount, model.totalCount)
    }

    Column(
        modifier = Modifier.fillMaxWidth().testTag("todo-request-graph-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .foldToggle(open = expanded) { expanded = !expanded }
                .padding(vertical = Tokens.Space.xs)
                .testTag("todo-request-graph-toggle"),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            JSectionHeader(
                title = stringResource(R.string.agents_todo_graph_title),
                trailing = progressText,
                modifier = Modifier.weight(1f),
            )
            JIcon(
                icon = if (expanded) PersonaIcons.expand else PersonaIcons.disclosure,
                contentDescription = null,
                size = Tokens.Space.l,
                tint = palette.ink3,
            )
        }

        if (expanded) {
            JCard(Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(Tokens.Space.m),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                ) {
                    TodoRequestGraphCanvas(
                        model = model,
                        hasRoot = hasRoot,
                        currentTodoId = currentTodoId,
                        lineage = lineage,
                        onOpenTodo = onOpenTodo,
                    )
                    Text(
                        text = stringResource(R.string.agents_todo_graph_tap_hint),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                    )
                }
            }
        }
    }
}

@Composable
private fun TodoRequestGraphCanvas(
    model: TodoRequestGraphModel,
    hasRoot: Boolean,
    currentTodoId: String,
    lineage: Set<String>,
    onOpenTodo: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val density = LocalDensity.current

    // Pure token-derived dimensions for phone-friendly 2D graph geometry (zero raw .dp literals).
    val cardWidth: Dp = Tokens.Size.box150 + Tokens.Space.xxl + Tokens.Space.xl
    val cardHeight: Dp = Tokens.Size.box80 + Tokens.Space.xl
    val gapX: Dp = Tokens.Space.xxl
    val gapY: Dp = Tokens.Space.m
    val pad: Dp = Tokens.Space.xs

    val colCount = (if (hasRoot) 1 else 0) + model.layers.coerceAtLeast(1)
    val rowCount = model.rows.coerceAtLeast(1)
    val totalWidth = pad * 2 + cardWidth * colCount + gapX * (colCount - 1).coerceAtLeast(0)
    val totalHeight = pad * 2 + cardHeight * rowCount + gapY * (rowCount - 1).coerceAtLeast(0)

    fun colX(col: Int): Dp = pad + (cardWidth + gapX) * col
    fun rowY(row: Int): Dp = pad + (cardHeight + gapY) * row

    val nodeByKey = remember(model) { model.nodes.associateBy { it.key } }
    val scrollState = rememberScrollState()
    val currentCol = remember(model, currentTodoId, hasRoot) {
        if (hasRoot && model.rootTodo?.id == currentTodoId) 0
        else model.nodes.firstOrNull { it.todoId == currentTodoId }?.let { if (hasRoot) it.layer else it.layer - 1 } ?: 0
    }
    LaunchedEffect(model.rootKey, currentTodoId, currentCol) {
        if (currentCol > 0) {
            val targetPx = with(density) { (colX(currentCol) - Tokens.Space.xl).toPx().toInt().coerceAtLeast(0) }
            scrollState.scrollTo(targetPx)
        }
    }

    Box(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(scrollState)
            .testTag("todo-request-graph-scroll"),
    ) {
        Box(modifier = Modifier.size(width = totalWidth, height = totalHeight)) {
            val edgeColor = palette.line
            val litColor = palette.accent
            val dotFill = palette.surface
            val dashPx = with(density) { Tokens.Space.xs.toPx() }
            val cornerRadiusPx = with(density) { Tokens.Radius.badge.toPx() }
            val strokeNormalPx = with(density) { Tokens.Size.line.toPx() }
            val strokeLitPx = with(density) { Tokens.Size.lineMedium.toPx() }
            val dotRadiusPx = with(density) { Tokens.Size.bar.toPx() }

            Canvas(modifier = Modifier.size(width = totalWidth, height = totalHeight)) {
                val cardWPx = cardWidth.toPx()
                val cardHPx = cardHeight.toPx()
                val gapXPx = gapX.toPx()
                val gapYPx = gapY.toPx()

                fun colXPx(col: Int): Float = colX(col).toPx()
                fun rowYPx(row: Int): Float = rowY(row).toPx()

                // Draw non-lit edges first, then lit lineage edges on top.
                val sortedEdges = model.edges.sortedBy { edge ->
                    if (edge.from in lineage && edge.to in lineage) 1 else 0
                }
                val dotPoints = LinkedHashMap<Pair<Float, Float>, Boolean>()

                for (edge in sortedEdges) {
                    val target = nodeByKey[edge.to] ?: continue
                    val fromCol: Int
                    val fromRow: Int
                    if (edge.from == ROOT_NODE_KEY) {
                        if (!hasRoot) continue
                        fromCol = 0
                        fromRow = 0
                    } else {
                        val src = nodeByKey[edge.from] ?: continue
                        fromCol = if (hasRoot) src.layer else src.layer - 1
                        fromRow = src.row
                    }
                    val toCol = if (hasRoot) target.layer else target.layer - 1
                    val toRow = target.row

                    val x1 = colXPx(fromCol) + cardWPx
                    val y1 = rowYPx(fromRow) + cardHPx / 2f
                    val x2 = colXPx(toCol)
                    val y2 = rowYPx(toRow) + cardHPx / 2f
                    val gapOut = x1 + gapXPx / 2f
                    val gapIn = x2 - gapXPx / 2f

                    val pts = if (toCol == fromCol + 1) {
                        listOf(Offset(x1, y1), Offset(gapOut, y1), Offset(gapOut, y2), Offset(x2, y2))
                    } else {
                        val gutter = if (toRow < fromRow) {
                            rowYPx(fromRow) - gapYPx / 2f
                        } else {
                            rowYPx(fromRow) + cardHPx + gapYPx / 2f
                        }
                        listOf(
                            Offset(x1, y1),
                            Offset(gapOut, y1),
                            Offset(gapOut, gutter),
                            Offset(gapIn, gutter),
                            Offset(gapIn, y2),
                            Offset(x2, y2),
                        )
                    }

                    val isLit = edge.from in lineage && edge.to in lineage
                    val strokeColor = if (isLit) litColor else edgeColor.copy(alpha = if (edge.dashed) 0.55f else 0.75f)
                    val path = buildRoundedConnectorPath(pts, cornerRadiusPx)
                    drawPath(
                        path = path,
                        color = strokeColor,
                        style = Stroke(
                            width = if (isLit) strokeLitPx else strokeNormalPx,
                            cap = StrokeCap.Round,
                            pathEffect = if (edge.dashed) PathEffect.dashPathEffect(floatArrayOf(dashPx, dashPx)) else null,
                        ),
                    )
                    val key = x1 to y1
                    dotPoints[key] = (dotPoints[key] == true) || isLit
                }

                for ((pt, isLit) in dotPoints) {
                    val center = Offset(pt.first, pt.second)
                    drawCircle(color = dotFill, radius = dotRadiusPx, center = center)
                    drawCircle(
                        color = if (isLit) litColor else edgeColor,
                        radius = dotRadiusPx,
                        center = center,
                        style = Stroke(width = strokeNormalPx),
                    )
                }
            }

            if (hasRoot) {
                val root = model.rootTodo!!
                val selected = root.id == currentTodoId
                RootGraphCard(
                    model = model,
                    selected = selected,
                    modifier = Modifier
                        .offset(x = colX(0), y = rowY(0))
                        .size(width = cardWidth, height = cardHeight),
                    onClick = if (selected) null else { { onOpenTodo(root.id) } },
                )
            }

            for (node in model.nodes) {
                val col = if (hasRoot) node.layer else node.layer - 1
                val selected = node.todoId == currentTodoId
                val inLineage = lineage.isEmpty() || node.key in lineage
                PieceGraphCard(
                    node = node,
                    selected = selected,
                    dimmed = !inLineage,
                    modifier = Modifier
                        .offset(x = colX(col), y = rowY(node.row))
                        .size(width = cardWidth, height = cardHeight),
                    onClick = if (selected) null else { { onOpenTodo(node.todoId) } },
                )
            }
        }
    }
}

@Composable
private fun RootGraphCard(
    model: TodoRequestGraphModel,
    selected: Boolean,
    modifier: Modifier,
    onClick: (() -> Unit)?,
) {
    val palette = PersonaTheme.palette
    val shape = RoundedCornerShape(Tokens.Radius.control)
    val borderColor = if (selected) palette.accent else palette.line
    val borderWidth = if (selected) Tokens.Size.lineMedium else Tokens.Size.line
    val bg = if (selected) palette.accentSoft else palette.sunken

    Column(
        modifier = modifier
            .clip(shape)
            .background(bg)
            .border(borderWidth, borderColor, shape)
            .then(if (onClick != null) Modifier.clickable(role = Role.Button, onClick = onClick) else Modifier)
            .padding(Tokens.Space.s)
            .testTag("todo-graph-root"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JIcon(PersonaIcons.workflow, null, size = Tokens.Size.markXS, tint = palette.ink3)
            Text(
                text = stringResource(R.string.agents_todo_graph_root_label),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (selected) {
                JTag(stringResource(R.string.agents_todo_graph_current), status = Status.Working)
            }
        }
        Text(
            text = model.rootTitle,
            style = PersonaTheme.type.caption,
            color = palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        Spacer(Modifier.weight(1f))
        val footer = when {
            model.rootCancelled -> model.rootCancelReason.ifBlank { stringResource(R.string.agents_todo_graph_state_cancelled) }
            model.rootQuote.isNotEmpty() -> stringResource(R.string.agents_todo_graph_root_quote, model.rootQuote)
            model.totalCount > 1 -> stringResource(R.string.agents_todo_graph_progress, model.doneCount, model.totalCount)
            else -> pluralStringResource(R.plurals.agents_todo_graph_pieces, model.totalCount, model.totalCount)
        }
        Text(
            text = footer,
            style = PersonaTheme.type.micro,
            color = palette.ink3,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun PieceGraphCard(
    node: RequestGraphNode,
    selected: Boolean,
    dimmed: Boolean,
    modifier: Modifier,
    onClick: (() -> Unit)?,
) {
    val palette = PersonaTheme.palette
    val shape = RoundedCornerShape(Tokens.Radius.control)
    val borderColor = when {
        selected -> palette.accent
        node.state == GraphNodeState.NeedsYou -> palette.needsYou.dot
        node.state == GraphNodeState.Failed -> palette.danger.dot
        else -> palette.line
    }
    val borderWidth = if (selected) Tokens.Size.lineMedium else Tokens.Size.line
    val bg = when {
        selected -> palette.accentSoft
        node.state == GraphNodeState.Queued -> palette.sunken
        else -> palette.surface
    }
    val cardAlpha = when {
        dimmed -> 0.45f
        node.state == GraphNodeState.Done -> 0.8f
        else -> 1f
    }

    val sep = stringResource(R.string.agents_todo_graph_list_sep)
    val deletedLabel = stringResource(R.string.agents_tasks_kernel_deleted_task)
    val detailLine = when {
        node.state == GraphNodeState.Queued && node.waitsFor.isNotEmpty() ->
            stringResource(
                R.string.agents_todo_graph_waits_for,
                node.waitsFor.joinToString(sep) { it.title.ifBlank { deletedLabel } },
            )
        node.detail.isNotEmpty() -> node.detail
        node.activeAgentCount > 0 ->
            pluralStringResource(R.plurals.agents_todo_agents, node.activeAgentCount, node.activeAgentCount)
        else -> stringResource(R.string.agents_todo_graph_no_agent)
    }

    Column(
        modifier = modifier
            .alpha(cardAlpha)
            .clip(shape)
            .background(bg)
            .border(borderWidth, borderColor, shape)
            .then(if (onClick != null) Modifier.clickable(role = Role.Button, onClick = onClick) else Modifier)
            .padding(Tokens.Space.s)
            .testTag("todo-graph-node-${node.todoId}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            GraphNodeStateTag(node.state)
            Spacer(Modifier.weight(1f))
            if (selected) {
                JTag(stringResource(R.string.agents_todo_graph_current), status = Status.Working)
            }
        }
        Text(
            text = node.title,
            style = PersonaTheme.type.caption,
            color = if (node.state == GraphNodeState.Done) palette.ink2 else palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        Spacer(Modifier.weight(1f))
        Text(
            text = detailLine,
            style = PersonaTheme.type.micro,
            color = if (node.state == GraphNodeState.NeedsYou || node.state == GraphNodeState.Failed) palette.ink2 else palette.ink3,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun GraphNodeStateTag(state: GraphNodeState) {
    when (state) {
        GraphNodeState.Queued -> JTag(stringResource(R.string.agents_todo_graph_state_queued))
        GraphNodeState.Ready -> JTag(stringResource(R.string.agents_todo_graph_state_ready), tone = Tone.Positive)
        GraphNodeState.Working -> JTag(stringResource(R.string.agents_todo_graph_state_working), status = Status.Working)
        GraphNodeState.NeedsYou -> JTag(stringResource(R.string.agents_todo_graph_state_needs_you), status = Status.NeedsYou)
        GraphNodeState.Review -> JTag(stringResource(R.string.agents_todo_graph_state_review), status = Status.Unread)
        GraphNodeState.Stopped -> JTag(stringResource(R.string.agents_todo_graph_state_stopped))
        GraphNodeState.Done -> JTag(stringResource(R.string.agents_todo_graph_state_done), tone = Tone.Positive)
        GraphNodeState.Cancelled -> JTag(stringResource(R.string.agents_todo_graph_state_cancelled))
        GraphNodeState.Failed -> JTag(stringResource(R.string.agents_todo_graph_state_failed), tone = Tone.Danger)
    }
}

/** Smooth orthogonal path with rounded turns matching Web `request-graph.ts` `roundedPath`. */
private fun buildRoundedConnectorPath(points: List<Offset>, radius: Float): Path {
    val path = Path()
    if (points.isEmpty()) return path
    path.moveTo(points[0].x, points[0].y)
    if (points.size == 1) return path
    for (i in 1 until points.lastIndex) {
        val prev = points[i - 1]
        val curr = points[i]
        val next = points[i + 1]
        val dx1 = curr.x - prev.x
        val dy1 = curr.y - prev.y
        val dx2 = next.x - curr.x
        val dy2 = next.y - curr.y
        val len1 = hypot(dx1, dy1)
        val len2 = hypot(dx2, dy2)
        if (len1 < 0.01f || len2 < 0.01f) {
            path.lineTo(curr.x, curr.y)
            continue
        }
        val r = min(radius, min(len1 / 2f, len2 / 2f))
        val bx = curr.x - (dx1 / len1) * r
        val by = curr.y - (dy1 / len1) * r
        val ax = curr.x + (dx2 / len2) * r
        val ay = curr.y + (dy2 / len2) * r
        path.lineTo(bx, by)
        path.quadraticTo(curr.x, curr.y, ax, ay)
    }
    val last = points.last()
    path.lineTo(last.x, last.y)
    return path
}
