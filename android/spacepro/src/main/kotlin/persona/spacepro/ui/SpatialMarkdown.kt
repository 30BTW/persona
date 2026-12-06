package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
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
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.delay
import persona.spacepro.R

/** Parsed block elements for calm, scannable spatial typography in PICO OS 6 chat timelines. */
sealed interface SpatialMarkdownBlock {
    data class Heading(val level: Int, val text: String) : SpatialMarkdownBlock
    data class Paragraph(val text: String) : SpatialMarkdownBlock
    data class BulletList(val items: List<String>) : SpatialMarkdownBlock
    data class OrderedList(val items: List<Pair<String, String>>) : SpatialMarkdownBlock
    data class BlockQuote(val text: String) : SpatialMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : SpatialMarkdownBlock
}

/** Pure Kotlin Markdown parser (no Android/Compose dependencies) for deterministic JVM tests. */
object SpatialMarkdownParser {
    private val headingRegex = Regex("^(#{1,4})\\s+(.+)$")
    private val bulletRegex = Regex("^[-*•]\\s+(.+)$")
    private val orderedRegex = Regex("^(\\d+[.)])\\s+(.+)$")
    private val fenceRegex = Regex("^```([A-Za-z0-9_+.#-]*).*$")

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
                    headingRegex.matches(cur) ||
                    cur.startsWith(">") ||
                    bulletRegex.matches(cur) ||
                    orderedRegex.matches(cur)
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
                    val startIdx = length
                    append(label)
                    addStyle(
                        SpanStyle(
                            color = linkInk,
                            fontWeight = FontWeight.SemiBold,
                            textDecoration = TextDecoration.Underline,
                        ),
                        startIdx,
                        length,
                    )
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
    data class Paragraph(val text: AnnotatedString) : FormattedMarkdownBlock
    data class BulletList(val items: List<AnnotatedString>) : FormattedMarkdownBlock
    data class OrderedList(val items: List<Pair<String, AnnotatedString>>) : FormattedMarkdownBlock
    data class BlockQuote(val text: AnnotatedString) : FormattedMarkdownBlock
    data class CodeBlock(val language: String, val code: String) : FormattedMarkdownBlock
}

/**
 * Spatial Markdown renderer built natively for PICO Spatial Compose 6.3.4:
 * memoizes both block parsing and inline `AnnotatedString` styling per `(markdown, palette)`
 * so typing or streaming never re-parses visible messages on every recomposition.
 */
@Composable
fun SpatialMarkdownText(
    markdown: String,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
) {
    val palette = LocalSpatialPalette.current
    val formatted = remember(markdown, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent) {
        SpatialMarkdownParser.parse(markdown).map { block ->
            fun inline(s: String) = formatSpatialInlineMarkdown(s, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            when (block) {
                is SpatialMarkdownBlock.Heading -> FormattedMarkdownBlock.Heading(block.level, inline(block.text))
                is SpatialMarkdownBlock.Paragraph -> FormattedMarkdownBlock.Paragraph(inline(block.text))
                is SpatialMarkdownBlock.BulletList -> FormattedMarkdownBlock.BulletList(block.items.map(::inline))
                is SpatialMarkdownBlock.OrderedList -> FormattedMarkdownBlock.OrderedList(block.items.map { it.first to inline(it.second) })
                is SpatialMarkdownBlock.BlockQuote -> FormattedMarkdownBlock.BlockQuote(inline(block.text))
                is SpatialMarkdownBlock.CodeBlock -> FormattedMarkdownBlock.CodeBlock(block.language, block.code)
            }
        }
    }
    if (formatted.isEmpty()) {
        Text(text = markdown, style = spatialBodyStyle(), color = textColor, modifier = modifier)
        return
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
                    Text(text = block.text, style = spatialBodyStyle(), color = textColor)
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
                    }
                }

                is FormattedMarkdownBlock.BlockQuote -> {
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
                }

                is FormattedMarkdownBlock.CodeBlock -> {
                    SpatialCodeCard(language = block.language, code = block.code)
                }
            }
        }
    }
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
            Button(
                onClick = {
                    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                    clipboard?.setPrimaryClip(ClipData.newPlainText("code", code))
                    confirmHaptic()
                    playSound(SpatialSoundCue.Success)
                    copied = true
                },
                size = ButtonDefaults.Small,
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
