package knowledge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Sectioned and compact rendering for kb_get (#26414).
//
// Leaving section empty (or "all") keeps the historical full rendering byte-for-byte so existing callers and
// tests are unaffected. Callers that want smaller inline payloads without spilling to disk can pass
// section="compact" (essentials of meta + summary + latest log tail), or read individual sections ("meta",
// "summary", "log", "messages") with optional recent_chars, limit and offset parameters.

const (
	kbGetDefaultRecentChars = 12000
	kbGetMaxRecentChars     = 24000
	kbGetCompactPeopleCap   = 8
	kbGetCompactListCap     = 10
	kbGetCompactSummaryCap  = 4000
	kbGetCompactLogLines    = 8
	kbGetDefaultLogLimit    = 30
	kbGetMaxLogLimit        = 200
)

// KBGetRecentChars validates section and computes the recentChars budget passed to kb.Engine.Get.
func KBGetRecentChars(section string, recentChars *int) (normalized string, chars int, err error) {
	sec := strings.ToLower(strings.TrimSpace(section))
	switch sec {
	case "", "all", "compact", "meta", "summary", "log", "messages":
	default:
		return "", 0, fmt.Errorf("unknown section %q: one of all, compact, meta, summary, log, messages", section)
	}
	if recentChars != nil {
		return sec, max(0, min(*recentChars, kbGetMaxRecentChars)), nil
	}
	switch sec {
	case "", "all", "messages":
		return sec, kbGetDefaultRecentChars, nil
	default:
		return sec, 0, nil
	}
}

// RenderKBGet formats a kb.Detail for the kb_get tool according to section, limit and offset.
// Auxiliary callbacks keep assistant-root concerns (review wording, to-do action lines, recordings lookup)
// decoupled from this package without introducing exported record types.
func RenderKBGet(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	switch section {
	case "meta":
		return FitKBGet(renderKBGetMeta(e, kind, d, reviewText), d.Path)
	case "summary":
		return FitKBGet(renderKBGetSummary(e, kind, d, limit, offset, minutesActions, recapActions), d.Path)
	case "log":
		return FitKBGet(renderKBGetLog(e, kind, d, limit, offset), d.Path)
	case "messages":
		return FitKBGet(renderKBGetMessages(kind, d, limit, offset, loc), d.Path)
	case "compact":
		return FitKBGet(renderKBGetCompact(e, kind, d, limit, reviewText, minutesActions, recapActions), d.Path)
	default:
		return renderKBGetFull(e, kind, d, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt)
	}
}

func formatMetaJSON(kind string, d *kb.Detail) (meta []byte, folded string) {
	meta = []byte(d.Meta)
	if kind == kb.KindProject {
		meta, folded = FoldPeople(meta, d.Links, filepath.Join(d.Path, "meta.json"))
	}
	var indented bytes.Buffer
	if json.Valid(meta) && json.Indent(&indented, bytes.TrimSpace(meta), "", "  ") == nil {
		meta = append(indented.Bytes(), '\n')
	}
	return meta, folded
}

// RenderKBGetBounded combines sectioned/compact rendering (#26414) with bounded head+tail output
// and byte-offset pagination (#26422). When no sub-section or line limit is requested
// (section is "" or "all" and limit == 0), offset is a byte offset into the full rendered output
// bounded by FitKBGetBounded (default 9000 bytes, preserving head metadata and latest tail).
// When a specific section or limit > 0 is requested, offset is a line offset handled by RenderKBGet,
// and an explicit maxBytes > 0 further bounds the resulting section output with FitKBGetBounded.
func RenderKBGetBounded(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, maxBytes, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	if (section == "" || section == "all") && limit == 0 {
		raw := renderKBGetFullRaw(e, kind, d, 0, 0, loc, lang, reviewText, minutesActions, recapActions, recordingsAt)
		return FitKBGetBounded(raw, d.Path, maxBytes, offset)
	}
	out := RenderKBGet(e, kind, d, section, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt)
	if maxBytes > 0 {
		return FitKBGetBounded(out, d.Path, maxBytes, 0)
	}
	return out
}

func renderKBGetFull(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	return FitKBGet(renderKBGetFullRaw(e, kind, d, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt), d.Path)
}

func renderKBGetFullRaw(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	meta, folded := formatMetaJSON(kind, d)
	var b strings.Builder
	review := reviewText
	if review != "" && EstTokens(d.Summary)+EstTokens(string(meta))+EstTokens(review) > GetMaxTokens/2 {
		b.WriteString(review)
		b.WriteString("\n\n")
		review = ""
	}
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
	if kind == kb.KindProject {
		if t, ok := e.ProjectTreeOf(d.ID); ok {
			b.WriteString(ProjectTreeText(t))
		}
	}
	if d.Summary != "" {
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", d.Summary)
	}
	if review != "" {
		fmt.Fprintf(&b, "\n%s\n", review)
	}
	if len(d.Log) > 0 {
		logLines := d.Log
		if limit > 0 || offset > 0 {
			logLines, _ = sliceTailLines(logLines, limit, offset)
		}
		if len(logLines) > 0 {
			fmt.Fprintf(&b, "\nlog.md (latest):\n%s\n", strings.Join(logLines, "\n"))
		}
	}
	if len(d.Moments) > 0 {
		fmt.Fprintf(&b, "\n%s\n", i18n.T(lang, "assistant-kb_tools.moments_heading"))
		for _, m := range d.Moments {
			fmt.Fprintf(&b, "- %s %s · %d comments · %s — %s\n", m.ID, m.At.In(loc).Format("2006-01-02"), m.Comments, m.Note, m.Text)
		}
	}
	if len(d.Minutes) > 0 { // a meeting's minutes, before the transcript the 12k cut may end early
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", m.Markdown)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
		}
	}
	if len(d.Recap) > 0 { // an all-day recording's recap (kb_day.go): a whole day's transcript is far past the cut
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", rc.Markdown)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
		}
	}
	// A meeting's photos (photos.md) and shared artifacts (artifacts.md): after the minutes' action items, before the transcript.
	if kind == kb.KindRecording {
		b.WriteString(e.RecordingMediaMarkdown(d.ID))
	}
	if (kind == kb.KindMeeting || kind == kb.KindEvent) && recordingsAt != nil {
		b.WriteString(recordingsAt(kind, d.ID))
	}
	writeTrimmedRecordingNote(&b, kind, d, loc)
	recent := d.Recent
	if recent != "" && (limit > 0 || offset > 0) {
		recent, _ = paginateTextLines(recent, limit, offset)
	}
	switch {
	case recent != "" && kind == kb.KindRecording:
		fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", recent)
	case recent != "":
		fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", recent)
	}
	return b.String()
}

func renderKBGetMeta(e *kb.Engine, kind string, d *kb.Detail, reviewText string) string {
	meta, folded := formatMetaJSON(kind, d)
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
	if kind == kb.KindProject {
		if t, ok := e.ProjectTreeOf(d.ID); ok {
			b.WriteString(ProjectTreeText(t))
		}
	}
	if reviewText != "" {
		fmt.Fprintf(&b, "\n%s\n", reviewText)
	}
	return b.String()
}

func renderKBGetSummary(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit, offset int,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	wrote := false
	if d.Summary != "" {
		body, note := paginateTextLines(d.Summary, limit, offset)
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", body)
		if note != "" {
			b.WriteString(note + "\n")
		}
		wrote = true
	}
	if len(d.Minutes) > 0 {
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			body, note := paginateTextLines(m.Markdown, limit, offset)
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", body)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
			if note != "" {
				b.WriteString(note + "\n")
			}
			wrote = true
		}
	}
	if len(d.Recap) > 0 {
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			body, note := paginateTextLines(rc.Markdown, limit, offset)
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", body)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
			if note != "" {
				b.WriteString(note + "\n")
			}
			wrote = true
		}
	}
	if kind == kb.KindRecording {
		if media := e.RecordingMediaMarkdown(d.ID); media != "" {
			b.WriteString(media)
			wrote = true
		}
	}
	if !wrote {
		b.WriteString("\n(no summary)\n")
	}
	return b.String()
}

func renderKBGetLog(e *kb.Engine, kind string, d *kb.Detail, limit, offset int) string {
	if limit <= 0 {
		limit = kbGetDefaultLogLimit
	}
	if limit > kbGetMaxLogLimit {
		limit = kbGetMaxLogLimit
	}
	if offset < 0 {
		offset = 0
	}
	var all []string
	var more bool
	if kind == kb.KindProject {
		want := offset + limit + 1 // +1 probe to report whether older entries remain
		fetched := e.Store.Log(d.ID, want)
		more = len(fetched) > offset+limit
		if more {
			fetched = fetched[len(fetched)-(offset+limit):]
		}
		all = fetched
	} else {
		raw, err := os.ReadFile(filepath.Join(d.Path, "log.md"))
		if err == nil {
			for _, ln := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
				if strings.TrimSpace(ln) != "" {
					all = append(all, ln)
				}
			}
			more = len(all) > offset+limit
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	page, total := sliceTailLines(all, limit, offset)
	if len(page) == 0 {
		if total == 0 {
			b.WriteString("\n(no log.md entries)\n")
		} else {
			fmt.Fprintf(&b, "\n(no log.md entries at offset=%d; total available=%d)\n", offset, total)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "\nlog.md (showing %d entries, offset=%d from latest):\n%s\n", len(page), offset, strings.Join(page, "\n"))
	if more {
		fmt.Fprintf(&b, "[more log entries available; pass section=\"log\", offset=%d, limit=%d]\n", offset+len(page), limit)
	}
	return b.String()
}

func renderKBGetMessages(kind string, d *kb.Detail, limit, offset int, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	writeTrimmedRecordingNote(&b, kind, d, loc)
	if d.Recent == "" {
		if kind == kb.KindRecording {
			b.WriteString("\n(no transcript available)\n")
		} else {
			b.WriteString("\n(no recent messages)\n")
		}
		return b.String()
	}
	body, note := paginateTextLines(d.Recent, limit, offset)
	if kind == kb.KindRecording {
		fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", body)
	} else {
		fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", body)
	}
	if note != "" {
		b.WriteString(note + "\n")
	}
	return b.String()
}

func renderKBGetCompact(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit int,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
) string {
	meta, foldNotes := compactMetaJSON(d.Meta, d.Links)
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json (compact):\n%s", d.Path, meta)
	if foldNotes != "" {
		b.WriteString(foldNotes)
	}
	b.WriteByte('\n')
	if kind == kb.KindProject {
		if t, ok := e.ProjectTreeOf(d.ID); ok {
			b.WriteString(ProjectTreeText(t))
		}
	}
	if reviewText != "" {
		fmt.Fprintf(&b, "\n%s\n", reviewText)
	}
	if d.Summary != "" {
		clipped := textfmt.Clip(d.Summary, kbGetCompactSummaryCap)
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", clipped)
		if clipped != d.Summary {
			b.WriteString("[summary truncated in compact view; pass section=\"summary\" for full text]\n")
		}
	}
	if len(d.Minutes) > 0 {
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			clipped := textfmt.Clip(m.Markdown, kbGetCompactSummaryCap)
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", clipped)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
			if clipped != m.Markdown {
				b.WriteString("[minutes truncated in compact view; pass section=\"summary\" for full text]\n")
			}
		}
	}
	if len(d.Recap) > 0 {
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			clipped := textfmt.Clip(rc.Markdown, kbGetCompactSummaryCap)
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", clipped)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
			if clipped != rc.Markdown {
				b.WriteString("[recap truncated in compact view; pass section=\"summary\" for full text]\n")
			}
		}
	}
	logCap := kbGetCompactLogLines
	if limit > 0 {
		logCap = min(limit, kbGetMaxLogLimit)
	}
	if len(d.Log) > 0 {
		tail := d.Log
		if len(tail) > logCap {
			tail = tail[len(tail)-logCap:]
		}
		fmt.Fprintf(&b, "\nlog.md (latest %d):\n%s\n", len(tail), strings.Join(tail, "\n"))
	}
	b.WriteString("\n[compact view; pass section=meta|summary|log|messages|all for full sections]\n")
	return b.String()
}

func compactMetaJSON(raw []byte, links []kb.Entry) ([]byte, string) {
	if !json.Valid(raw) {
		return raw, ""
	}
	out := raw
	var notes []string
	// Fold bulky string-array fields (people, chats, items, projects, keywords) to keep compact view small.
	foldList := func(key string, capN int, preferLinksKind string) {
		var obj map[string]json.RawMessage
		if json.Unmarshal(out, &obj) != nil {
			return
		}
		val, ok := obj[key]
		if !ok {
			return
		}
		var list []string
		if json.Unmarshal(val, &list) != nil || len(list) <= capN {
			return
		}
		shown := make([]string, 0, capN)
		if preferLinksKind != "" {
			listed := make(map[string]bool, len(list))
			for _, id := range list {
				listed[id] = true
			}
			taken := map[string]bool{}
			for _, l := range links {
				if l.Kind == preferLinksKind && listed[l.ID] && !taken[l.ID] && len(shown) < capN {
					shown = append(shown, l.ID)
					taken[l.ID] = true
				}
			}
			for _, id := range list {
				if !taken[id] && len(shown) < capN {
					shown = append(shown, id)
					taken[id] = true
				}
			}
		} else {
			shown = list[:capN]
		}
		short, err := json.Marshal(shown)
		if err != nil {
			return
		}
		if replaced, ok := replaceTopKey(out, key, short); ok {
			out = replaced
			notes = append(notes, fmt.Sprintf("[%s folded: %d of %d shown; pass section=\"meta\" for full metadata]", key, len(shown), len(list)))
		}
	}
	foldList("people", kbGetCompactPeopleCap, kb.KindPerson)
	foldList("chats", kbGetCompactListCap, kb.KindChat)
	foldList("items", kbGetCompactListCap, "")
	foldList("projects", kbGetCompactListCap, kb.KindProject)
	foldList("keywords", kbGetCompactListCap, "")

	var indented bytes.Buffer
	if json.Indent(&indented, bytes.TrimSpace(out), "", "  ") == nil {
		out = append(indented.Bytes(), '\n')
	}
	noteText := ""
	if len(notes) > 0 {
		noteText = strings.Join(notes, "\n") + "\n"
	}
	return out, noteText
}

func writeTrimmedRecordingNote(b *strings.Builder, kind string, d *kb.Detail, loc *time.Location) {
	var trimmed struct {
		At   *time.Time                  `json:"trimmed_at"`
		Kind recordingwire.RecordingKind `json:"kind"`
	}
	switch {
	case kind != kb.KindRecording || json.Unmarshal(d.Meta, &trimmed) != nil || trimmed.At == nil:
	case trimmed.Kind == kb.RecordingDay:
		fmt.Fprintf(b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the recap above is kept, until "+
			"assistant.minutes_days after the day (0 means forever, the default), and it can't be written again.\n", trimmed.At.In(loc).Format("2006-01-02"))
	default:
		fmt.Fprintf(b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the minutes above are kept, until "+
			"assistant.minutes_days after the meeting (0 means forever, the default), and they can't be made again.\n", trimmed.At.In(loc).Format("2006-01-02"))
	}
}

// sliceTailLines slices chronological lines from the end: offset=0 selects the newest limit lines.
func sliceTailLines(lines []string, limit, offset int) ([]string, int) {
	total := len(lines)
	if offset < 0 {
		offset = 0
	}
	end := total - offset
	if end <= 0 {
		return nil, total
	}
	start := 0
	if limit > 0 && end-limit > 0 {
		start = end - limit
	}
	return lines[start:end], total
}

// paginateTextLines applies optional 0-based line offset and limit to multiline text.
func paginateTextLines(text string, limit, offset int) (string, string) {
	if limit <= 0 && offset <= 0 {
		return text, ""
	}
	trimmed := strings.TrimSuffix(text, "\n")
	lines := strings.Split(trimmed, "\n")
	total := len(lines)
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return "", fmt.Sprintf("[lines %d..%d of %d: no more lines]", offset, offset, total)
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	body := strings.Join(lines[offset:end], "\n")
	if end < total {
		return body, fmt.Sprintf("[showing lines %d-%d of %d; pass offset=%d, limit=%d for more]", offset+1, end, total, end, max(limit, end-offset))
	}
	if offset > 0 {
		return body, fmt.Sprintf("[showing lines %d-%d of %d]", offset+1, end, total)
	}
	return body, ""
}
