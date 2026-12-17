package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import persona.core.domain.ShareRedact
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.spacepro.R
import java.net.URI

enum class SpatialTableAlignment { Left, Center, Right }

data class SpatialMarkdownLink(
    val label: String,
    val url: String,
    val host: String,
)

/** Parsed block elements for calm, scannable spatial typography in PICO OS 6 chat timelines. */
sealed interface SpatialMarkdownBlock {
    data class Heading(val level: Int, val text: String) : SpatialMarkdownBlock
    data class Paragraph(val text: String) : SpatialMarkdownBlock
    data class BulletList(val items: List<String>) : SpatialMarkdownBlock
    data class OrderedList(val items: List<Pair<String, String>>) : SpatialMarkdownBlock
    data class BlockQuote(val text: String) : SpatialMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : SpatialMarkdownBlock
    data object HorizontalRule : SpatialMarkdownBlock
    data class Table(
        val headers: List<String>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<String>>,
    ) : SpatialMarkdownBlock
}

/**
 * Strictly validates external Markdown link URLs so untrusted agent/tool output can never dispatch
 * `javascript:`, `file:`, `intent:`, `content:`, `data:`, or control-character URIs.
 */
object SpatialLinkSanitizer {
    fun sanitizeExternalUrl(raw: String): String? {
        val candidate = raw.trim()
        if (candidate.isEmpty() || candidate.length > 2048) return null
        if (candidate.any { it.isISOControl() || it.isWhitespace() }) return null
        val uri = runCatching { URI(candidate) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase() ?: return null
        if (scheme != "http" && scheme != "https") return null
        val host = uri.host?.trim().orEmpty()
        if (host.isEmpty()) return null
        return candidate
    }

    fun hostOf(url: String): String =
        runCatching { URI(url).host?.removePrefix("www.").orEmpty() }.getOrDefault("")

    /** Extracts unique safe `[label](url)` links in document order for 1-pinch-friendly spatial link chips. */
    fun extractLinks(text: String): List<SpatialMarkdownLink> {
        if (!text.contains("](")) return emptyList()
        val seen = LinkedHashSet<String>()
        val result = mutableListOf<SpatialMarkdownLink>()
        var i = 0
        val n = text.length
        while (i < n) {
            if (text[i] == '[') {
                val closeBracket = text.indexOf(']', startIndex = i + 1)
                val closeParen = if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    text.indexOf(')', startIndex = closeBracket + 2)
                } else {
                    -1
                }
                if (closeParen > closeBracket + 2) {
                    val label = text.substring(i + 1, closeBracket).trim()
                    val rawUrl = text.substring(closeBracket + 2, closeParen)
                    val safeUrl = sanitizeExternalUrl(rawUrl)
                    if (safeUrl != null && seen.add(safeUrl)) {
                        val host = hostOf(safeUrl)
                        result += SpatialMarkdownLink(
                            label = label.ifEmpty { host.ifEmpty { safeUrl } },
                            url = safeUrl,
                            host = host,
                        )
                    }
                    i = closeParen + 1
                    continue
                }
            }
            i++
        }
        return result
    }
}

/**
 * Splits long parsed Markdown replies into bounded chunks so `LazyColumn` virtualizes long agent
 * reports across multiple list items without stalling a frame during scroll.
 */
object SpatialMarkdownChunker {
    const val DEFAULT_MAX_BLOCKS = 8
    const val DEFAULT_MAX_CHARS = 2_400

    fun estimateBlockChars(block: SpatialMarkdownBlock): Int = when (block) {
        is SpatialMarkdownBlock.Heading -> block.text.length + 16
        is SpatialMarkdownBlock.Paragraph -> block.text.length
        is SpatialMarkdownBlock.BulletList -> block.items.sumOf { it.length + 4 }
        is SpatialMarkdownBlock.OrderedList -> block.items.sumOf { it.first.length + it.second.length + 4 }
        is SpatialMarkdownBlock.BlockQuote -> block.text.length + 16
        is SpatialMarkdownBlock.CodeBlock -> block.code.length + 48
        SpatialMarkdownBlock.HorizontalRule -> 16
        is SpatialMarkdownBlock.Table -> {
            block.headers.sumOf { it.length + 4 } +
                block.rows.sumOf { row -> row.sumOf { it.length + 4 } } + 64
        }
    }

    fun chunk(
        blocks: List<SpatialMarkdownBlock>,
        maxBlocksPerChunk: Int = DEFAULT_MAX_BLOCKS,
        maxCharsPerChunk: Int = DEFAULT_MAX_CHARS,
    ): List<List<SpatialMarkdownBlock>> {
        if (blocks.isEmpty()) return emptyList()
        val blockCap = maxBlocksPerChunk.coerceAtLeast(1)
        val charCap = maxCharsPerChunk.coerceAtLeast(1)
        val chunks = mutableListOf<List<SpatialMarkdownBlock>>()
        var current = mutableListOf<SpatialMarkdownBlock>()
        var currentChars = 0
        for (block in blocks) {
            val weight = estimateBlockChars(block)
            if (current.isNotEmpty() && (current.size >= blockCap || currentChars + weight > charCap)) {
                chunks += current
                current = mutableListOf()
                currentChars = 0
            }
            current += block
            currentChars += weight
        }
        if (current.isNotEmpty()) chunks += current
        return chunks
    }
}

/** Pure Kotlin Markdown parser (no Android/Compose dependencies) with bounded LRU memoization. */
object SpatialMarkdownParser {
    private val headingRegex = Regex("^(#{1,4})\\s+(.+)$")
    private val bulletRegex = Regex("^[-*•]\\s+(.+)$")
    private val orderedRegex = Regex("^(\\d+[.)])\\s+(.+)$")
    private val fenceRegex = Regex("^```([A-Za-z0-9_+.#-]*).*$")
    private val hrRegex = Regex("^([-*_])(?:\\s*\\1){2,}$")
    private val tableAlignCellRegex = Regex("^:?-{3,}:?$")

    private val parsedCache = BoundedMemoryLru<String, List<SpatialMarkdownBlock>>(
        maxEntries = 256,
        maxBytes = 4L * 1024L * 1024L,
    )

    fun parseCached(raw: String): List<SpatialMarkdownBlock> {
        if (raw.isBlank()) return emptyList()
        parsedCache.get(raw)?.let { return it }
        val parsed = parse(raw)
        parsedCache.put(raw, parsed, (raw.length.toLong() * 2L).coerceAtLeast(32L))
        return parsed
    }

    fun parse(raw: String): List<SpatialMarkdownBlock> {
        if (raw.isBlank()) return emptyList()
        val lines = raw.replace("\r\n", "\n").split('\n')
        val blocks = mutableListOf<SpatialMarkdownBlock>()
        var i = 0

        while (i < lines.size) {
            val line = lines[i]
            val trimmed = line.trim()
            if (trimmed.isEmpty()) {
                i++
                continue
            }

            val fence = fenceRegex.matchEntire(trimmed)
            if (fence != null) {
                val lang = fence.groupValues[1].trim()
                val codeLines = mutableListOf<String>()
                i++
                while (i < lines.size && !lines[i].trim().startsWith("```")) {
                    codeLines += lines[i]
                    i++
                }
                if (i < lines.size) i++ // skip closing fence
                blocks += SpatialMarkdownBlock.CodeBlock(lang, codeLines.joinToString("\n"))
                continue
            }

            if (hrRegex.matches(trimmed)) {
                blocks += SpatialMarkdownBlock.HorizontalRule
                i++
                continue
            }

            if (i + 1 < lines.size && isTableStart(trimmed, lines[i + 1].trim())) {
                val headers = splitTableRow(trimmed)
                val alignments = parseTableAlignments(lines[i + 1].trim(), headers.size)
                i += 2
                val rows = mutableListOf<List<String>>()
                while (i < lines.size) {
                    val rowTrimmed = lines[i].trim()
                    if (rowTrimmed.isEmpty() || !rowTrimmed.contains('|') || fenceRegex.matches(rowTrimmed)) break
                    val rawCells = splitTableRow(rowTrimmed)
                    if (rawCells.isEmpty()) break
                    val normalized = List(headers.size) { col -> rawCells.getOrNull(col).orEmpty() }
                    rows += normalized
                    i++
                }
                blocks += SpatialMarkdownBlock.Table(headers, alignments, rows)
                continue
            }

            val heading = headingRegex.matchEntire(trimmed)
            if (heading != null) {
                blocks += SpatialMarkdownBlock.Heading(
                    level = heading.groupValues[1].length,
                    text = heading.groupValues[2].trim(),
                )
                i++
                continue
            }

            if (trimmed.startsWith(">")) {
                val quoteLines = mutableListOf<String>()
                while (i < lines.size && lines[i].trim().startsWith(">")) {
                    val cleaned = lines[i].trim().removePrefix(">").trim()
                    if (cleaned.isNotEmpty()) quoteLines += cleaned
                    i++
                }
                if (quoteLines.isNotEmpty()) {
                    blocks += SpatialMarkdownBlock.BlockQuote(quoteLines.joinToString("\n"))
                }
                continue
            }

            if (bulletRegex.matches(trimmed)) {
                val items = mutableListOf<String>()
                while (i < lines.size) {
                    val m = bulletRegex.matchEntire(lines[i].trim()) ?: break
                    items += m.groupValues[1].trim()
                    i++
                }
                blocks += SpatialMarkdownBlock.BulletList(items)
                continue
            }

            if (orderedRegex.matches(trimmed)) {
                val items = mutableListOf<Pair<String, String>>()
                while (i < lines.size) {
                    val m = orderedRegex.matchEntire(lines[i].trim()) ?: break
                    items += m.groupValues[1] to m.groupValues[2].trim()
                    i++
                }
                blocks += SpatialMarkdownBlock.OrderedList(items)
                continue
            }

            val paraLines = mutableListOf<String>()
            while (i < lines.size) {
                val cur = lines[i].trim()
                if (
                    cur.isEmpty() ||
                    fenceRegex.matches(cur) ||
                    hrRegex.matches(cur) ||
                    headingRegex.matches(cur) ||
                    cur.startsWith(">") ||
                    bulletRegex.matches(cur) ||
                    orderedRegex.matches(cur) ||
                    (i + 1 < lines.size && isTableStart(cur, lines[i + 1].trim()))
                ) {
                    break
                }
                paraLines += lines[i]
                i++
            }
            if (paraLines.isNotEmpty()) {
                blocks += SpatialMarkdownBlock.Paragraph(paraLines.joinToString("\n"))
            }
        }
        return blocks
    }

    private fun isTableStart(headerLine: String, separatorLine: String): Boolean {
        if (!headerLine.contains('|') || !separatorLine.contains('|')) return false
        val headers = splitTableRow(headerLine)
        val sepCells = splitTableRow(separatorLine)
        if (headers.size < 2 || sepCells.size != headers.size) return false
        return sepCells.all { tableAlignCellRegex.matches(it) }
    }

    private fun splitTableRow(line: String): List<String> {
        val stripped = line.trim().removePrefix("|").removeSuffix("|")
        if (stripped.isBlank()) return emptyList()
        return stripped.split('|').map { it.trim() }
    }

    private fun parseTableAlignments(separatorLine: String, count: Int): List<SpatialTableAlignment> {
        val cells = splitTableRow(separatorLine)
        return List(count) { idx ->
            val cell = cells.getOrNull(idx).orEmpty()
            val left = cell.startsWith(":")
            val right = cell.endsWith(":")
            when {
                left && right -> SpatialTableAlignment.Center
                right -> SpatialTableAlignment.Right
                else -> SpatialTableAlignment.Left
            }
        }
    }
}

/** Formats inline Markdown (`**bold**`, `*italic*`, `` `code` ``, `[label](url)`) into an [AnnotatedString]. */
internal fun formatSpatialInlineMarkdown(
    text: String,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
): AnnotatedString = buildAnnotatedString {
    var i = 0
    val n = text.length
    while (i < n) {
        when {
            text[i] == '`' -> {
                val end = text.indexOf('`', startIndex = i + 1)
                if (end > i + 1) {
                    val code = text.substring(i + 1, end)
                    val startIdx = length
                    append(" ")
                    append(code)
                    append(" ")
                    addStyle(
                        SpanStyle(
                            fontFamily = FontFamily.Monospace,
                            fontWeight = FontWeight.Medium,
                            color = codeInk,
                            background = codeBg,
                        ),
                        startIdx,
                        length,
                    )
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '*' && text[i + 1] == '*' -> {
                val end = text.indexOf("**", startIndex = i + 2)
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '*' && (i + 1 < n && text[i + 1] != ' ') -> {
                val end = text.indexOf('*', startIndex = i + 1)
                if (end > i + 1 && text[end - 1] != ' ') {
                    val inner = text.substring(i + 1, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '[' -> {
                val closeBracket = text.indexOf(']', startIndex = i + 1)
                val closeParen = if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    text.indexOf(')', startIndex = closeBracket + 2)
                } else {
                    -1
                }
                if (closeParen > closeBracket + 2) {
                    val label = text.substring(i + 1, closeBracket)
                    val safeUrl = SpatialLinkSanitizer.sanitizeExternalUrl(text.substring(closeBracket + 2, closeParen))
                    val startIdx = length
                    append(label)
                    if (safeUrl != null) {
                        addStyle(
                            SpanStyle(
                                color = linkInk,
                                fontWeight = FontWeight.SemiBold,
                                textDecoration = TextDecoration.Underline,
                            ),
                            startIdx,
                            length,
                        )
                    }
                    i = closeParen + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            else -> {
                append(text[i])
                i++
            }
        }
    }
}

private sealed interface FormattedMarkdownBlock {
    data class Heading(val level: Int, val text: AnnotatedString) : FormattedMarkdownBlock
    data class Paragraph(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class BulletList(val items: List<AnnotatedString>, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class OrderedList(val items: List<Pair<String, AnnotatedString>>, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class BlockQuote(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : FormattedMarkdownBlock
    data object HorizontalRule : FormattedMarkdownBlock
    data class Table(
        val headers: List<AnnotatedString>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<AnnotatedString>>,
    ) : FormattedMarkdownBlock
}

/**
 * Spatial Markdown renderer built natively for PICO Spatial Compose 6.3.4:
 * memoizes both block parsing and inline `AnnotatedString` styling per `(markdown, palette)`.
 */
@Composable
fun SpatialMarkdownText(
    markdown: String,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
) {
    val blocks = remember(markdown) { SpatialMarkdownParser.parseCached(markdown) }
    if (blocks.isEmpty()) {
        Text(text = markdown, style = spatialBodyStyle(), color = textColor, modifier = modifier)
        return
    }
    SpatialMarkdownBlocks(
        blocks = blocks,
        modifier = modifier,
        textColor = textColor,
    )
}

/** Renders a pre-parsed slice of [SpatialMarkdownBlock]s (used directly by virtualized chunked chat rows). */
@Composable
fun SpatialMarkdownBlocks(
    blocks: List<SpatialMarkdownBlock>,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
) {
    val palette = LocalSpatialPalette.current
    val formatted = remember(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent) {
        blocks.map { block ->
            fun inline(s: String) = formatSpatialInlineMarkdown(s, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            when (block) {
                is SpatialMarkdownBlock.Heading -> FormattedMarkdownBlock.Heading(block.level, inline(block.text))
                is SpatialMarkdownBlock.Paragraph -> FormattedMarkdownBlock.Paragraph(
                    text = inline(block.text),
                    links = SpatialLinkSanitizer.extractLinks(block.text),
                )
                is SpatialMarkdownBlock.BulletList -> FormattedMarkdownBlock.BulletList(
                    items = block.items.map(::inline),
                    links = block.items.flatMap(SpatialLinkSanitizer::extractLinks).distinctBy(SpatialMarkdownLink::url),
                )
                is SpatialMarkdownBlock.OrderedList -> FormattedMarkdownBlock.OrderedList(
                    items = block.items.map { it.first to inline(it.second) },
                    links = block.items.flatMap { SpatialLinkSanitizer.extractLinks(it.second) }.distinctBy(SpatialMarkdownLink::url),
                )
                is SpatialMarkdownBlock.BlockQuote -> FormattedMarkdownBlock.BlockQuote(
                    text = inline(block.text),
                    links = SpatialLinkSanitizer.extractLinks(block.text),
                )
                is SpatialMarkdownBlock.CodeBlock -> FormattedMarkdownBlock.CodeBlock(block.language, block.code)
                SpatialMarkdownBlock.HorizontalRule -> FormattedMarkdownBlock.HorizontalRule
                is SpatialMarkdownBlock.Table -> FormattedMarkdownBlock.Table(
                    headers = block.headers.map(::inline),
                    alignments = block.alignments,
                    rows = block.rows.map { row -> row.map(::inline) },
                )
            }
        }
    }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        formatted.forEach { block ->
            when (block) {
                is FormattedMarkdownBlock.Heading -> {
                    val style = when (block.level) {
                        1 -> spatialTitleStyle()
                        2 -> spatialSubtitleStyle().copy(fontSize = 19.sp)
                        else -> spatialSubtitleStyle()
                    }
                    Text(text = block.text, style = style, color = textColor)
                }

                is FormattedMarkdownBlock.Paragraph -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(text = block.text, style = spatialBodyStyle(), color = textColor)
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BulletList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEach { item ->
                            Row(
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = "•", style = spatialBodyStyle(), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.OrderedList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEach { (marker, item) ->
                            Row(
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = marker, style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BlockQuote -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.quoteBg)
                                .padding(horizontal = 14.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.Top,
                        ) {
                            Box(
                                modifier = Modifier
                                    .width(3.dp)
                                    .height(24.dp)
                                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                    .background(palette.accent),
                            )
                            Spacer(modifier = Modifier.width(12.dp))
                            Text(text = block.text, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary, modifier = Modifier.weight(1f))
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.CodeBlock -> {
                    SpatialCodeCard(language = block.language, code = block.code)
                }

                FormattedMarkdownBlock.HorizontalRule -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = 4.dp)
                            .height(1.dp)
                            .background(palette.subtleBorder),
                    )
                }

                is FormattedMarkdownBlock.Table -> {
                    SpatialMarkdownTable(block = block, textColor = textColor)
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExternalLinkChips(links: List<SpatialMarkdownLink>) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val uriHandler = LocalUriHandler.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        links.take(4).forEach { link ->
            val desc = stringResource(R.string.spacepro_open_link_desc, link.label)
            val chipLabel = if (link.host.isNotBlank() && !link.label.contains(link.host, ignoreCase = true)) {
                "${link.label} · ${link.host}"
            } else {
                link.label
            }
            Button(
                onClick = {
                    val safe = SpatialLinkSanitizer.sanitizeExternalUrl(link.url) ?: return@Button
                    confirmHaptic()
                    val opened = runCatching {
                        uriHandler.openUri(safe)
                        true
                    }.getOrDefault(false)
                    if (!opened) {
                        val _ = runCatching {
                            context.startActivity(
                                Intent(Intent.ACTION_VIEW, Uri.parse(safe)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                            )
                        }
                    }
                },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { contentDescription = desc },
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.accent,
                ),
            ) {
                Text(
                    text = chipLabel,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun SpatialMarkdownTable(
    block: FormattedMarkdownBlock.Table,
    textColor: Color,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, shape)
            .horizontalScroll(rememberScrollState()),
    ) {
        Column(modifier = Modifier.width(IntrinsicSize.Max)) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(palette.codeHeaderBg)
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                block.headers.forEachIndexed { idx, cell ->
                    Text(
                        text = cell,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        textAlign = tableAlignToCompose(block.alignments.getOrNull(idx)),
                        modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                    )
                }
            }
            block.rows.forEachIndexed { rowIdx, row ->
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(1.dp)
                        .background(palette.subtleBorder),
                )
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(if (rowIdx % 2 == 1) palette.readingInset else Color.Transparent)
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    horizontalArrangement = Arrangement.spacedBy(16.dp),
                ) {
                    row.forEachIndexed { colIdx, cell ->
                        Text(
                            text = cell,
                            style = spatialMetaStyle(),
                            color = textColor,
                            textAlign = tableAlignToCompose(block.alignments.getOrNull(colIdx)),
                            modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                        )
                    }
                }
            }
        }
    }
}

private fun tableAlignToCompose(align: SpatialTableAlignment?): TextAlign = when (align) {
    SpatialTableAlignment.Center -> TextAlign.Center
    SpatialTableAlignment.Right -> TextAlign.End
    else -> TextAlign.Start
}

@Composable
private fun SpatialCodeCard(
    language: String,
    code: String,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var copied by remember(code) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_800L)
            copied = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius)),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(palette.codeHeaderBg)
                .padding(horizontal = 14.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = language.ifBlank { "code" },
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = palette.codeHeaderInk,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            val copyText = {
                val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                clipboard?.setPrimaryClip(ClipData.newPlainText("code", ShareRedact.stripHubCredentialsInText(code)))
                confirmHaptic()
                playSound(SpatialSoundCue.Success)
                copied = true
            }
            Button(
                onClick = copyText,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(if (copied) R.string.spacepro_code_copied else R.string.spacepro_code_copy),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = 14.dp, vertical = 12.dp),
        ) {
            Text(
                text = code,
                style = spatialMetaStyle().copy(
                    fontFamily = FontFamily.Monospace,
                    fontSize = 15.sp,
                    lineHeight = 22.sp,
                ),
                color = palette.codeInk,
            )
        }
    }
}
