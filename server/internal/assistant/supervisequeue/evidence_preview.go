package supervisequeue

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/task/taskfiles"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	evidencePreviewBudget  = 6 * 1024
	reportPreviewLimit     = 3000
	diagnosticPreviewLimit = 4000
)

var (
	criterionEvidence = lazyre.New(`^criterion [1-9][0-9]* \[`)
	fileLine          = lazyre.New(`^(?:[a-zA-Z]:)?(?:[~/\\.]?[/\\])?(?:[\pL\pN_. -]+[/\\])*([\pL\pN_. -]+):[1-9][0-9]*(?::[1-9][0-9]*)?$`)
)

// Charge each displayed line for its contents, newline and indentation.
func evidenceBytes(s string) int {
	if s == "" {
		return 0
	}
	return lineBytes(s)
}

func lineBytes(s string) int { return len(s) + 5 + 4*strings.Count(s, "\n") }

func entryEvidenceBytes(e prompts.SuperviseEntry) int {
	n := evidenceBytes(e.Said) + evidenceBytes(e.DeliveryEvidence) + evidenceBytes(e.EvidencePreviewNote)
	for _, line := range e.Evidence {
		if !criterionEvidence.MatchString(line) {
			n += evidenceBytes(line)
		}
	}
	if e.Review != nil {
		n += evidenceBytes(e.Review.Findings)
	}
	if e.Closeout != nil {
		for _, line := range e.Closeout.Did {
			n += evidenceBytes(line)
		}
	}
	return n
}

// Keep the representation used by older managers for report fingerprints.
func legacyReportExcerpt(s string) string {
	return legacyDiagnosticExcerpt(s, "agent report", reportPreviewLimit)
}

func legacyDiagnosticExcerpt(s, label string, limit int) string {
	return textfmt.ClipBytes(textfmt.ShapeHeadTail(s, limit, label), limit)
}

func legacyEvidencePreviews(entries []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	var out []prompts.SuperviseEntry
	for i, e := range entries {
		if exceedsLegacyEvidenceLimit(e) {
			if out == nil {
				out = slices.Clone(entries)
			}
			out[i] = legacyEvidencePreview(e)
		}
	}
	if out == nil {
		return entries
	}
	return out
}

func exceedsLegacyEvidenceLimit(e prompts.SuperviseEntry) bool {
	return len(e.Said) > reportPreviewLimit || len(e.DeliveryEvidence) > diagnosticPreviewLimit ||
		e.Review != nil && len(e.Review.Findings) > diagnosticPreviewLimit
}

func legacyEvidencePreview(e prompts.SuperviseEntry) prompts.SuperviseEntry {
	if len(e.Said) > reportPreviewLimit {
		e.Said = boundedDiagnosticExcerpt(e.Said, "agent report", reportPreviewLimit)
	}
	if len(e.DeliveryEvidence) > diagnosticPreviewLimit {
		e.DeliveryEvidence = boundedDiagnosticExcerpt(e.DeliveryEvidence, "delivery evidence", diagnosticPreviewLimit)
	}
	if e.Review != nil && len(e.Review.Findings) > diagnosticPreviewLimit {
		review := *e.Review
		review.Findings = boundedDiagnosticExcerpt(review.Findings, "review findings", diagnosticPreviewLimit)
		e.Review = &review
	}
	return e
}

// A cutoff just above the field limit can add lines. Charge their indentation too.
func boundedDiagnosticExcerpt(text, label string, limit int) string {
	budget := evidenceBytes(text)
	for {
		excerpt := legacyDiagnosticExcerpt(text, label, limit)
		if excess := evidenceBytes(excerpt) - budget; excess > 0 {
			limit -= excess
		} else {
			return excerpt
		}
	}
}

// Budget the same grouped evidence the template displays. The projection drops repeated evidence
// and earlier closeouts before allocating any space. Fall back per task so an oversized, unfit
// task does not undo structured previews for other tasks. A nil result needs only the legacy render.
func compactEvidencePreview(entries []prompts.SuperviseEntry, contextDedup bool) []prompts.SuperviseEntry {
	out := slices.Clone(entries)
	if contextDedup {
		out = slices.Concat(prompts.SuperviseTasks(entries, true)...)
	}
	groups := make(map[string][]int)
	for i, e := range out {
		if e.ID != "" && !e.Rewound {
			groups[e.ID] = append(groups[e.ID], i)
		} else {
			out[i] = legacyEvidencePreview(e)
		}
	}
	changed := false
	for _, indexes := range groups {
		total, oversized := 0, false
		for _, i := range indexes {
			total += entryEvidenceBytes(out[i])
			oversized = oversized || exceedsLegacyEvidenceLimit(out[i])
		}
		if total <= evidencePreviewBudget && !oversized {
			continue
		}
		task := make([]prompts.SuperviseEntry, len(indexes))
		for j, i := range indexes {
			task[j] = out[i]
		}
		// Files shared by the template belong to the display. Match references against
		// each original signal's handovers, even when a later signal supplied the index.
		original := task
		if contextDedup {
			original = make([]prompts.SuperviseEntry, 0, len(indexes))
			for _, e := range entries {
				if e.ID == task[0].ID && !e.Rewound {
					original = append(original, e)
				}
			}
		}
		legacy := legacyEvidencePreviews(task)
		budget := 0
		for _, e := range legacy {
			budget += entryEvidenceBytes(e)
		}
		candidate := slices.Clone(task)
		if compactTaskEvidence(candidate, original, legacy, min(evidencePreviewBudget, budget)) {
			changed = true
			legacy = candidate
		}
		for j, i := range indexes {
			out[i] = legacy[j]
		}
	}
	if !changed {
		return nil
	}
	return out
}

type evidenceSection struct {
	entry   int
	text    *string
	sources []string
	rows    []evidenceLine
	limit   int
}

type evidenceLine struct {
	text, short, kept                  string
	key, explicitRef, hasLoc, selected bool
}

type evidenceChange struct {
	text    string
	omitted int
}

func compactTaskEvidence(task, original, legacy []prompts.SuperviseEntry, budget int) bool {
	var sections []evidenceSection
	fixed, duplicates := 0, 0
	savings := make([]int, len(task))
	var closeoutSources []string
	for i := range task {
		e := &task[i]
		source := original[i]
		e.Evidence = slices.Clone(e.Evidence)
		add := func(text *string, fallback string, limit int, delivery bool, sources []string) {
			if *text == "" {
				return
			}
			if upstreamEvidenceCut(*text) || !utf8.ValidString(*text) {
				*text = fallback
				fixed += evidenceBytes(*text)
				return
			}
			rows := evidenceLines(*text, delivery)
			if limit > 0 && len(rows) == 1 && len(rows[0].text) > limit && rows[0].short == "" {
				*text = fallback
				fixed += evidenceBytes(*text)
				return
			}
			sections = append(sections, evidenceSection{i, text, sources, rows, limit})
		}
		add(&e.Said, legacy[i].Said, reportPreviewLimit, false, workerEvidenceSources(source, e.Said))
		for j := range e.Evidence {
			if !criterionEvidence.MatchString(e.Evidence[j]) {
				add(&e.Evidence[j], e.Evidence[j], 0, false, workerEvidenceSources(source, e.Evidence[j]))
			}
		}
		if e.Review != nil {
			review := *e.Review
			e.Review = &review
			var sources []string
			if e.Kind == SigReview && prompts.CleanRelayID(e.ID) != "" {
				sources = []string{fmt.Sprintf("For saved review findings from round %d, use task_get(id=%q, view=\"full\").", e.Round, e.ID)}
			}
			add(&review.Findings, legacy[i].Review.Findings, diagnosticPreviewLimit, false, sources)
		}
		add(&e.DeliveryEvidence, legacy[i].DeliveryEvidence, diagnosticPreviewLimit, true, nil)
		if e.Closeout != nil {
			var removed, saved int
			e.Closeout, removed, saved = dedupCloseoutExplanation(e.Closeout)
			if removed > 0 {
				duplicates += removed
				savings[i] += saved
				closeoutSources = append(closeoutSources, workerTranscriptSource(*e))
			}
			for _, line := range e.Closeout.Did {
				fixed += evidenceBytes(line)
			}
		}
	}

	// A single task note is charged after choosing lines. Reclaim space by rerunning the same
	// priority order if its actual sources and count need more than the unused budget.
	for reserve := 0; reserve < budget-fixed; {
		if !selectEvidenceLines(sections, budget-fixed-reserve) {
			return false
		}
		changes := make([]evidenceChange, len(sections))
		remaining := budget - fixed
		entrySavings := slices.Clone(savings)
		sources := slices.Clone(closeoutSources)
		omitted, noteEntry := duplicates, 0
		for i, section := range sections {
			change := section.change()
			if change.omitted == 0 {
				remaining -= evidenceBytes(*section.text)
				continue
			}
			changes[i] = change
			remaining -= evidenceBytes(change.text)
			omitted += change.omitted
			entrySavings[section.entry] += len(*section.text) - len(change.text)
			sources = append(sources, section.sources...)
		}
		if omitted == 0 {
			return false
		}
		for i, saved := range entrySavings {
			if saved > entrySavings[noteEntry] {
				noteEntry = i
			}
		}
		note := evidencePreviewNote(omitted, sources)
		charge := evidenceBytes(note)
		deficit := max(charge-remaining, charge-entrySavings[noteEntry])
		if deficit > 0 {
			reserve = max(charge, reserve+deficit, remaining+1)
			continue
		}
		for i, section := range sections {
			if changes[i].omitted > 0 {
				*section.text = changes[i].text
			}
		}
		for i := range task {
			task[i].Evidence = slices.DeleteFunc(task[i].Evidence, func(s string) bool { return s == "" })
		}
		task[noteEntry].EvidencePreviewNote = note
		return true
	}
	return false
}

func evidencePreviewNote(omitted int, sources []string) string {
	parts := []string{fmt.Sprintf("Evidence preview shortened. Omitted or shortened %d lines.", omitted)}
	for _, source := range sources {
		if source != "" && !slices.Contains(parts, source) {
			parts = append(parts, source)
		}
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func workerEvidenceSources(e prompts.SuperviseEntry, text string) []string {
	if text == "" {
		return nil
	}
	var sources []string
	if transcript := workerTranscriptSource(e); transcript != "" {
		sources = append(sources, transcript)
	}
	if file := workerEvidenceSource(e, text); file != "" {
		sources = append(sources, file)
	}
	return sources
}

func workerTranscriptSource(e prompts.SuperviseEntry) string {
	if _, bound := noticeKey(e); !bound || e.LastAt.Before(e.TurnWork) ||
		prompts.CleanRelayID(e.TurnMachine) == "" || prompts.CleanRelayID(e.AgentID) == "" {
		return ""
	}
	return fmt.Sprintf("Related worker transcript: agent_read(machine=%q, session_id=%q).", e.TurnMachine, e.AgentID)
}

// Only an exact handover can translate a worker's file reference to a local copy.
// The hint names the worker's file without claiming that it contains the omitted text.
func workerEvidenceSource(e prompts.SuperviseEntry, text string) string {
	if _, bound := noticeKey(e); len(e.Files) == 0 || !bound || e.LastAt.Before(e.TurnWork) ||
		strings.Contains(text, "\n\u2014\n") {
		return ""
	}
	paths := taskfiles.Paths(text)
	if len(paths) != 1 {
		return ""
	}
	ref := paths[0]
	destination := ""
	for _, file := range e.Files {
		if file.Error != "" || file.Path != ref && file.OriginalPath != ref {
			continue
		}
		if destination != "" && destination != file.Path || file.Path == "" || !utf8.ValidString(file.Path) ||
			strings.ContainsAny(file.Path, "<>") || strings.ContainsFunc(file.Path, unicode.IsControl) {
			return ""
		}
		destination = file.Path
	}
	if destination == "" {
		return ""
	}
	return fmt.Sprintf("Worker session %q cites the handed-over file %q.", e.AgentID, destination)
}

func upstreamEvidenceCut(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "\u2026" || strings.Contains(line, "truncated: kept head+tail") ||
			strings.HasPrefix(line, "[TRUNCATED:") {
			return true
		}
	}
	return false
}

func dedupCloseoutExplanation(c *prompts.SuperviseCloseout) (*prompts.SuperviseCloseout, int, int) {
	preview := *c
	preview.Did = nil
	removed, saved := 0, 0
	for _, line := range c.Did {
		if line != "" && slices.Contains(preview.Did, line) && !explicitEvidenceReference(line) {
			removed++
			saved += len(line)
			continue
		}
		preview.Did = append(preview.Did, line)
	}
	if removed == 0 {
		return c, 0, 0
	}
	return &preview, removed, saved
}

func explicitEvidenceReference(line string) bool {
	trimmed := strings.ToLower(strings.TrimLeft(line, " \t-*"))
	return strings.HasPrefix(trimmed, "file:") || strings.HasPrefix(trimmed, "artifact:") ||
		strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://")
}

func keyEvidence(line string) bool {
	line = strings.ToLower(line)
	for _, phrase := range []string{
		"not yet verified", "not yet tested", "not yet run", "not yet checked",
		"didn't run", "wasn't tested", "wasn't verified", "could not verify", "could not confirm",
		"didn\u2019t run", "wasn\u2019t tested", "wasn\u2019t verified",
		"\u963b\u65ad", "\u963b\u585e", "\u5931\u8d25", "\u9519\u8bef", "\u8df3\u8fc7", "\u672a\u9a8c\u8bc1", // i18n-ignore: match worker input
		"\u4e0d\u4e00\u81f4", "\u51b2\u7a81", "\u7f3a\u5931", "\u4e25\u91cd", // i18n-ignore: match worker input
		"\u5931\u6557", "\u672a\u691c\u8a3c", "\u30d6\u30ed\u30c3\u30af", "\u30b9\u30ad\u30c3\u30d7", "\u30a8\u30e9\u30fc", // i18n-ignore: match worker input
	} {
		if strings.Contains(line, phrase) {
			return true
		}
	}
	negative := false
	for word := range strings.FieldsFuncSeq(line, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_')
	}) {
		switch word {
		case "p0", "p1", "block", "blocked", "blocking", "blocker", "fail", "fails", "failed", "failure", "failures",
			"error", "errors", "skip", "skips", "skipped", "unverified", "missing", "version", "revision",
			"mismatch", "mismatches", "mismatched", "conflict", "conflicts", "conflicting",
			"contradict", "contradicts", "contradiction", "contradictory", "contradicted", "inconsistent":
			return true
		case "run", "verified", "tested", "checked":
			if negative {
				return true
			}
		}
		negative = word == "not"
	}
	return false
}

func evidenceLines(text string, delivery bool) []evidenceLine {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	rows := make([]evidenceLine, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if delivery {
			// Each verification row is authoritative except for its explicitly labelled output.
			rows = append(rows, evidenceLine{text: line, short: deliveryWithoutOutput(line), explicitRef: true})
			continue
		}
		if marker := evidenceFence(line); marker != "" {
			end := i + 1
			for end < len(lines) && !(strings.HasPrefix(evidenceFence(lines[end]), marker) && strings.Trim(strings.TrimSpace(lines[end]), marker[:1]) == "") {
				end++
			}
			last := min(end+1, len(lines))
			block := lines[i:last]
			// Fences are atomic. Preserve a block containing a protected finding or a reference.
			row := evidenceLine{text: strings.Join(block, "\n"), explicitRef: end == len(lines)}
			for _, part := range block {
				row.key = row.key || keyEvidence(part)
				row.explicitRef = row.explicitRef || explicitEvidenceReference(part)
			}
			rows = append(rows, row)
			i = last - 1
			continue
		}
		explicit := explicitEvidenceReference(line)
		short := ""
		if !explicit {
			short = evidenceLocations(line)
		}
		rows = append(rows, evidenceLine{
			text: line, short: short, key: keyEvidence(line),
			explicitRef: explicit, hasLoc: short != "",
		})
	}
	return rows
}

func evidenceFence(line string) string {
	line = strings.TrimLeft(line, " ")
	if len(line) < 3 || line[0] != 0x60 && line[0] != '~' {
		return ""
	}
	end := 1
	for end < len(line) && line[end] == line[0] {
		end++
	}
	if end < 3 || line[0] == 0x60 && strings.ContainsRune(line[end:], 0x60) {
		return ""
	}
	return line[:end]
}

func deliveryWithoutOutput(line string) string {
	// i18n-ignore: match the existing labels on verifier output in the delivery template
	for _, label := range []string{"untrusted verifier output", "\u4e0d\u53ef\u4fe1\u7684\u6838\u9a8c\u5668\u8f93\u51fa", "\u4fe1\u983c\u3067\u304d\u306a\u3044\u691c\u8a3c\u30c4\u30fc\u30eb\u306e\u51fa\u529b"} {
		prefix := " [" + label + ": "
		if at := strings.LastIndex(line, prefix); at >= 0 && strings.HasSuffix(line, "]") {
			if _, err := strconv.Unquote(line[at+len(prefix) : len(line)-1]); err == nil {
				return line[:at]
			}
		}
	}
	return ""
}

// Only blocking findings and explicit references may reserve space before the three filling tiers.
func selectEvidenceLines(sections []evidenceSection, budget int) bool {
	room := make([]int, len(sections))
	for j, section := range sections {
		room[j] = budget
		if section.limit > 0 && len(*section.text) > section.limit {
			room[j] = min(room[j], section.limit)
		}
		for i := range section.rows {
			row := &section.rows[i]
			row.selected = row.key || row.explicitRef
			row.kept = ""
			if row.selected {
				row.kept = row.text
				if row.short != "" && len(row.short) < len(row.text) {
					row.kept = row.short
				}
				cost := lineBytes(row.kept)
				budget -= cost
				room[j] -= cost
			}
		}
		if room[j] < 0 {
			return false
		}
	}
	if budget < 0 {
		return false
	}
	for tier := range 3 {
		for j, section := range sections {
			tail := len(section.rows) - 1
			if tier == 2 {
				for tail > 0 && strings.TrimSpace(section.rows[tail].text) == "" {
					tail--
				}
			}
			for n := range section.rows {
				i := n
				if tier == 2 && n > 0 && n <= tail {
					// Give the endpoints priority over ordinary interior context.
					i = n - 1
					if n == 1 {
						i = tail
					}
				}
				row := &section.rows[i]
				if row.selected && row.kept == row.text {
					continue
				}
				if tier == 0 && !row.key || tier == 1 && (row.key || !row.hasLoc) || tier == 2 && (row.key || row.hasLoc) {
					continue
				}
				cost := lineBytes(row.text)
				if row.selected {
					cost -= lineBytes(row.kept)
				}
				if cost <= budget && cost <= room[j] {
					budget -= cost
					room[j] -= cost
					row.kept, row.selected = row.text, true
				}
			}
		}
	}
	return true
}

func (s evidenceSection) change() evidenceChange {
	var kept []string
	omitted := 0
	for _, row := range s.rows {
		if row.selected {
			kept = append(kept, row.kept)
		}
		if (!row.selected || row.kept != row.text) && strings.TrimSpace(row.text) != "" {
			omitted += 1 + strings.Count(row.text, "\n")
		}
	}
	text := strings.Join(kept, "\n")
	if omitted == 0 || len(text) >= len(*s.text) {
		return evidenceChange{}
	}
	return evidenceChange{text, omitted}
}

func evidenceLocationWord(r rune) bool {
	return !unicode.IsSpace(r) && r != 0x60 && !strings.ContainsRune("'\"()[]{}<>,;", r)
}

// Lexical locations are display hints. An apostrophe inside a word cannot start a quoted path.
func evidenceLocations(line string) string {
	if !strings.Contains(line, ":") {
		return ""
	}
	var refs []string
	add := func(token, quoted string) bool {
		token = strings.TrimRight(token, ".:")
		match := fileLine.FindStringSubmatch(token)
		if match == nil || strings.HasPrefix(token, "//") || !strings.ContainsFunc(match[1], unicode.IsLetter) ||
			!strings.ContainsAny(token, "/\\") && !strings.Contains(match[1], ".") {
			return false
		}
		if strings.Contains(token, " ") {
			token = quoted
		}
		if !slices.Contains(refs, token) {
			refs = append(refs, token)
		}
		return true
	}
	for start := 0; start < len(line); {
		r, size := utf8.DecodeRuneInString(line[start:])
		prev, _ := utf8.DecodeLastRuneInString(line[:start])
		if (r == 0x60 || r == '\'' || r == '"') && (start == 0 || !evidenceLocationWord(prev)) {
			if end := strings.IndexRune(line[start+size:], r); end >= 0 {
				end += start + size
				if add(line[start+size:end], line[start:end+size]) {
					start = end + size
					continue
				}
			}
		}
		if !evidenceLocationWord(r) {
			start += size
			continue
		}
		end := strings.IndexFunc(line[start:], func(r rune) bool { return !evidenceLocationWord(r) })
		if end < 0 {
			end = len(line) - start
		}
		if token := line[start : start+end]; strings.Contains(token, ":") {
			add(token, "")
		}
		start += end
	}
	if len(refs) == 0 {
		return ""
	}
	return "[Evidence locations: " + strings.Join(refs, ", ") + "]"
}
