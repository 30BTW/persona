package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	exportTool         = "study_export"
	maxExportBytes     = 28 << 10
	maxPreviewBytes    = 2000
	maxExportLimit     = 200
	defaultExportLimit = 100
	maxExportTopic     = 120
)

var (
	exportFormats   = []string{"csv", "tsv", "markdown"}
	exportStatuses  = []string{"all", "due", "weak", "shaky", "solid", "new", "drafts"}
	exportUIFilters = []string{"all", "due", "weak", "drafts"}
)

func validExportFormat(f string) bool { return f == "csv" || f == "tsv" || f == "markdown" }

func validExportStatus(s string) bool {
	for _, v := range exportStatuses {
		if s == v {
			return true
		}
	}
	return false
}

func validExportUIFilter(s string) bool {
	for _, v := range exportUIFilters {
		if s == v {
			return true
		}
	}
	return false
}

// exportQuery is the validated request for one read-only export.
type exportQuery struct {
	format          string
	topic           string
	status          string
	includeSchedule bool
	limit           int
}

// exportEntry is one card or draft flattened for export. The text is kept
// raw here and sanitized per format when rendered.
type exportEntry struct {
	topic   string
	front   string
	back    string
	id      string
	status  string
	reviews uint64
	lapses  uint64
	due     string
}

// cleanExportTopic removes control characters, BiDi and other format marks,
// turns whitespace controls into spaces and collapses runs of whitespace.
func cleanExportTopic(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// draftExportTopic uses the same cleaning and maxTopic truncation as topicOf
// for the fallback to a source title, then strips export-unsafe characters.
func draftExportTopic(d Draft) string {
	if t := cleanTopic(d.Topic); t != "" {
		if cleaned := cleanExportTopic(t); cleaned != "" {
			return cleaned
		}
	}
	if t := cleanTopic(d.Source.Title); t != "" {
		if cleaned := cleanExportTopic(t); cleaned != "" {
			return cleaned
		}
	}
	return untitledTopic
}

func cardExportTopic(c *Card) string {
	if t := cleanExportTopic(c.Topic); t != "" {
		return t
	}
	if t := cleanTopic(c.Source.Title); t != "" {
		if cleaned := cleanExportTopic(t); cleaned != "" {
			return cleaned
		}
	}
	return untitledTopic
}

func cardExportDue(c *Card) string {
	if c.FSRS.Due.IsZero() {
		return ""
	}
	return c.FSRS.Due.UTC().Format(time.DateOnly)
}

func exportTopicMatches(entryTopic, filter string) bool {
	return filter == "" || strings.EqualFold(entryTopic, filter)
}

// collectExport gathers matching entries in deterministic order (topic, then
// stable card or draft ID, then text), applies the limit and reports the total
// matched before the limit. It never changes the state.
func collectExport(st state, sched scheduler, now time.Time, loc *time.Location, newPerDay int, q exportQuery) ([]exportEntry, int) {
	entries := make([]exportEntry, 0)
	if q.status == "drafts" {
		for _, d := range st.Drafts {
			topic := draftExportTopic(d)
			if !exportTopicMatches(topic, q.topic) {
				continue
			}
			entries = append(entries, exportEntry{
				topic:  topic,
				front:  d.Front,
				back:   d.Back,
				id:     d.ID,
				status: "draft",
			})
		}
	} else {
		tallies := recentTallies(st, now)
		add := func(c *Card) {
			topic := cardExportTopic(c)
			if !exportTopicMatches(topic, q.topic) {
				return
			}
			cs := scoreCard(sched, c, tallies[c.ID], now)
			if q.status == statusWeak || q.status == statusShaky || q.status == statusSolid || q.status == statusNew {
				if cs.Status != q.status {
					return
				}
			}
			entries = append(entries, exportEntry{
				topic:   topic,
				front:   c.Front,
				back:    c.Back,
				id:      c.ID,
				status:  cs.Status,
				reviews: c.FSRS.Reps,
				lapses:  c.FSRS.Lapses,
				due:     cardExportDue(c),
			})
		}
		if q.status == "due" {
			for _, c := range queue(st, now, loc, newPerDay) {
				add(c)
			}
		} else {
			for _, c := range st.Cards {
				add(c)
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.topic != b.topic {
			return a.topic < b.topic
		}
		if a.id != b.id {
			return a.id < b.id
		}
		if a.front != b.front {
			return a.front < b.front
		}
		return a.back < b.back
	})
	total := len(entries)
	if len(entries) > q.limit {
		entries = entries[:q.limit]
	}
	return entries, total
}

// sanitizeExportCell removes invalid UTF-8, dangerous control characters and
// BiDi or other format marks. CSV keeps line breaks and tabs; TSV turns tabs
// and line breaks into spaces before the formula guard runs.
func sanitizeExportCell(s string, tsv bool) string {
	s = strings.ToValidUTF8(s, "")
	if tsv {
		s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ").Replace(s)
	} else {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || (!tsv && r == '\t'):
			b.WriteRune(r)
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// exportFormulaRisk reports whether a spreadsheet would read a cell as a
// formula, including a trigger after leading spaces, tabs or line breaks.
func exportFormulaRisk(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return true
	}
	trimmed := strings.TrimLeftFunc(s, unicode.IsSpace)
	if trimmed == "" {
		return false
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return true
	}
	return false
}

func exportGuard(s string) string {
	if exportFormulaRisk(s) {
		return "'" + s
	}
	return s
}

func exportCell(s string, tsv bool) string {
	return exportGuard(sanitizeExportCell(s, tsv))
}

func exportColumns(q exportQuery) []string {
	cols := []string{"front", "back", "topic"}
	if q.includeSchedule {
		cols = append(cols, "status", "reviews", "lapses", "due_utc")
	}
	return cols
}

func exportRowValues(q exportQuery, e exportEntry) []string {
	row := []string{e.front, e.back, e.topic}
	if q.includeSchedule {
		row = append(row, e.status, strconv.FormatUint(e.reviews, 10), strconv.FormatUint(e.lapses, 10), e.due)
	}
	return row
}

func writeCSVRecord(record []string) string {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(record)
	w.Flush()
	return buf.String()
}

func exportCSVHeader(q exportQuery) string {
	return writeCSVRecord(exportColumns(q))
}

func exportCSVRow(q exportQuery, e exportEntry) string {
	values := exportRowValues(q, e)
	record := make([]string, len(values))
	for i, v := range values {
		record[i] = exportCell(v, false)
	}
	return writeCSVRecord(record)
}

func exportTSVHeader(q exportQuery) string {
	return strings.Join(exportColumns(q), "\t") + "\n"
}

func exportTSVRow(q exportQuery, e exportEntry) string {
	values := exportRowValues(q, e)
	record := make([]string, len(values))
	for i, v := range values {
		record[i] = exportCell(v, true)
	}
	return strings.Join(record, "\t") + "\n"
}

var markdownEscaper = strings.NewReplacer(
	`\`, `\\`,
	"`", "\\`",
	`*`, `\*`,
	`_`, `\_`,
	`~`, `\~`,
	`[`, `\[`,
	`]`, `\]`,
	`<`, `\<`,
	`>`, `\>`,
	`#`, `\#`,
	`!`, `\!`,
	`|`, `\|`,
	`&`, `\&`,
	`$`, `\$`,
)

func escapeMarkdownLine(line string) string {
	line = strings.Trim(line, " \t")
	if line == "" {
		return ""
	}
	line = markdownEscaper.Replace(line)
	if line[0] >= '0' && line[0] <= '9' {
		i := 0
		for i < len(line) && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i < len(line) && (line[i] == '.' || line[i] == ')') {
			line = line[:i] + `\` + line[i:]
		}
	}
	switch line[0] {
	case '-', '+', '=':
		line = `\` + line
	}
	return line
}

func escapeMarkdown(s string) string {
	s = sanitizeExportCell(s, false)
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = escapeMarkdownLine(line)
	}
	return strings.Join(lines, "\n")
}

func exportMarkdownCard(q exportQuery, index int, e exportEntry, newTopic bool) string {
	var b strings.Builder
	if newTopic {
		fmt.Fprintf(&b, "## Topic: %s\n\n", escapeMarkdown(e.topic))
	}
	fmt.Fprintf(&b, "### Card %d (id: %s)\n\n", index, escapeMarkdown(e.id))
	b.WriteString("**Question:**\n")
	b.WriteString(escapeMarkdown(e.front))
	b.WriteString("\n\n**Answer:**\n")
	b.WriteString(escapeMarkdown(e.back))
	b.WriteString("\n")
	if q.includeSchedule {
		due := e.due
		if due == "" {
			due = "-"
		}
		fmt.Fprintf(&b, "\n**Schedule:** status=%s, reviews=%d, lapses=%d, due_utc=%s\n", e.status, e.reviews, e.lapses, due)
	}
	b.WriteString("\n")
	return b.String()
}

// exportTopicMeta quotes the topic for the metadata line. Characters that
// could split a CSV row, open a formula cell, close a Markdown comment or
// break the quote are escaped, so the metadata line is one safe cell.
func exportTopicMeta(topic string) string {
	if topic == "" {
		return "any"
	}
	var b strings.Builder
	b.WriteByte('\'')
	prevHyphen := false
	for _, r := range topic {
		if r == '-' {
			if prevHyphen {
				b.WriteString("\\u002d")
			} else {
				b.WriteRune('-')
			}
			prevHyphen = true
			continue
		}
		prevHyphen = false
		switch r {
		case '\\', '\'', '"', ',', '<', '>':
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func exportMeta(q exportQuery, exported, total int, truncated bool) string {
	return fmt.Sprintf("format=%s status=%s topic=%s include_schedule=%t limit=%d exported=%d total=%d truncated=%t",
		q.format, q.status, exportTopicMeta(q.topic), q.includeSchedule, q.limit, exported, total, truncated)
}

func exportMetaRecord(q exportQuery, prefix string, exported, total int, truncated bool) string {
	meta := prefix + " " + exportMeta(q, exported, total, truncated)
	cols := len(exportColumns(q))
	if q.format == "tsv" {
		return meta + strings.Repeat("\t", max(0, cols-1)) + "\n"
	}
	record := make([]string, cols)
	record[0] = meta
	return writeCSVRecord(record)
}

func exportHeader(q exportQuery, exported, total int, truncated bool) string {
	if q.format == "markdown" {
		return "<!-- study_export " + exportMeta(q, exported, total, truncated) + " -->\n"
	}
	return exportMetaRecord(q, "# study_export", exported, total, truncated)
}

func exportFooter(q exportQuery, exported, total int, truncated bool) string {
	if q.format == "markdown" {
		return "<!-- end study_export " + exportMeta(q, exported, total, truncated) + " -->\n"
	}
	return exportMetaRecord(q, "# end study_export", exported, total, truncated)
}

func exportEmptyText(q exportQuery) string {
	return fmt.Sprintf("Nothing matches this export (format=%s, status=%s, topic=%s): 0 matched, nothing exported. Try status=all or another topic.",
		q.format, q.status, exportTopicMeta(q.topic))
}

// buildExport formats entries into the requested format within maxBytes. It
// only adds whole records (CSV or TSV) or whole card blocks (Markdown), so a
// truncated export never cuts a row or card in half. The header and footer
// always state the format, filter, counts and truncation truthfully.
func buildExport(q exportQuery, entries []exportEntry, total int, maxBytes int) (string, int, bool) {
	if total == 0 {
		return exportEmptyText(q), 0, false
	}
	var body string
	switch q.format {
	case "csv":
		body = exportCSVHeader(q)
	case "tsv":
		body = exportTSVHeader(q)
	default:
		body = "# Study cards\n\n"
	}
	base := exportHeader(q, 0, total, true) + body + exportFooter(q, 0, total, true)
	if len(base) > maxBytes {
		// Callers always give the metadata enough room (see
		// TestExportWorstCaseMetadataFitsPreviewBudget); keep a compact, bounded
		// metadata line if a smaller budget is ever passed.
		line := fmt.Sprintf("# study_export format=%s status=%s topic=omitted include_schedule=%t limit=%d exported=0 total=%d truncated=true\n",
			q.format, q.status, q.includeSchedule, q.limit, total)
		for len(line) > maxBytes {
			line = line[:max(0, len(line)-1)]
		}
		return line, 0, true
	}
	exported := 0
	for i, e := range entries {
		k := i + 1
		var block string
		switch q.format {
		case "csv":
			block = exportCSVRow(q, e)
		case "tsv":
			block = exportTSVRow(q, e)
		default:
			newTopic := i == 0 || entries[i-1].topic != e.topic
			block = exportMarkdownCard(q, k, e, newTopic)
		}
		truncated := k < total
		candidate := exportHeader(q, k, total, truncated) + body + block + exportFooter(q, k, total, truncated)
		if len(candidate) > maxBytes {
			break
		}
		body += block
		exported = k
	}
	truncated := exported < total
	text := exportHeader(q, exported, total, truncated) + body + exportFooter(q, exported, total, truncated)
	return text, exported, truncated
}
