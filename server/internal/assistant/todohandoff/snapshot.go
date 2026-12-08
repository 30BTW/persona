// Package todohandoff extracts predecessor transcript evidence and renders bounded,
// deterministic context handoff snapshots for to-do continuations (#12980).
//
//persona:layer library
package todohandoff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// MaxSummaryRunes is the hard rune cap on a rendered to-do context handoff summary.
	MaxSummaryRunes = 16000

	// InitialPromptCap is the high rune cap used to preserve the original initial task prompt
	// verbatim before explicit truncation kicks in.
	InitialPromptCap = 8000

	handoffStartMarker = "[To-do context handoff · internal context]"
	handoffEndMarker   = "== End of to-do context handoff; the task prompt follows =="
)

var (
	reminderRe = lazyre.New(`(?s)<system-reminder\b[^>]*>.*?</system-reminder>`)
	dataURIRe  = lazyre.New(`data:image/[\w.+-]+;base64,[A-Za-z0-9+/=]+`)
	patchRe    = lazyre.New(`(?m)^\*\*\* (?:Add File|Update File|Delete File|Move to): (.+)$`)
	exitRe     = lazyre.New(`(?i)\bexit(?:ed)?(?:\s+code)?[:\s]+(-?\d+)`)
	failRe     = lazyre.New(`\bFAIL\s+(\S+)`)
)

type renderLevel struct {
	initialPromptCap int
	openingTurnCap   int
	requestCap       int
	decisionCap      int
	turnCount        int
	turnCap          int
	fileCap          int
	cmdCap           int
	diffFileCap      int
}

var renderLevels = []renderLevel{
	{initialPromptCap: InitialPromptCap, openingTurnCap: 4000, requestCap: 2000, decisionCap: 20, turnCount: 8, turnCap: 600, fileCap: 25, cmdCap: 12, diffFileCap: 40},
	{initialPromptCap: InitialPromptCap, openingTurnCap: 4000, requestCap: 1200, decisionCap: 15, turnCount: 6, turnCap: 400, fileCap: 18, cmdCap: 8, diffFileCap: 25},
	{initialPromptCap: 6000, openingTurnCap: 2400, requestCap: 800, decisionCap: 10, turnCount: 4, turnCap: 240, fileCap: 12, cmdCap: 6, diffFileCap: 15},
	{initialPromptCap: 4000, openingTurnCap: 1200, requestCap: 400, decisionCap: 6, turnCount: 2, turnCap: 160, fileCap: 8, cmdCap: 4, diffFileCap: 10},
	{initialPromptCap: 2400, openingTurnCap: 600, requestCap: 240, decisionCap: 4, turnCount: 1, turnCap: 120, fileCap: 5, cmdCap: 3, diffFileCap: 5},
}

// ResolveInitialPrompt selects the canonical initial task prompt for a to-do handoff from
// the persisted to-do notes and (when complete) the predecessor's opening user turn.
//
// When to-do notes are present, they remain available even if the predecessor transcript was
// truncated or had many turns. If the opening transcript turn duplicates the to-do notes
// (including optional Persona runtime trailers), it is deduplicated from RecentTurns; when
// it carries distinct instructions, PreserveOpeningTurn keeps it protected from short turn
// clipping and tail eviction.
func ResolveInitialPrompt(todoNotes, todoID, sourceMachine, sourceSession string, turns []prompts.TodoContextTurn, transcriptTruncated bool) (initialPrompt, sourceHint string, remainingTurns []prompts.TodoContextTurn, preserveOpeningTurn bool) {
	notes := CleanText(stripPriorTodoHandoff(transcript.StripInjected(todoNotes)))
	notesHint := todoNotesSourceHint(todoID)
	transcriptHint := TranscriptSourceHint(sourceMachine, sourceSession)
	hasOpening := !transcriptTruncated && len(turns) > 0 && turns[0].Speaker != "assistant"

	switch {
	case notes == "" && hasOpening:
		return turns[0].Text, transcriptHint, turns[1:], false
	case notes == "":
		return "", notesHint, turns, false
	case !hasOpening:
		return notes, notesHint, turns, false
	case turnDuplicatesInitial(turns[0].Text, notes):
		return notes, notesHint, turns[1:], false
	default:
		return notes, notesHint, turns, true
	}
}

// TranscriptSourceHint formats a human-readable source reference for a predecessor transcript.
func TranscriptSourceHint(machine, session string) string {
	machine = strings.TrimSpace(machine)
	session = strings.TrimSpace(session)
	switch {
	case machine != "" && session != "":
		return "predecessor transcript " + machine + "/" + session
	case session != "":
		return "predecessor transcript " + session
	default:
		return "the predecessor session transcript"
	}
}

func todoNotesSourceHint(todoID string) string {
	if id := strings.TrimSpace(todoID); id != "" {
		return "to-do " + id + " notes"
	}
	return "the to-do notes"
}

// RenderSnapshot renders data within MaxSummaryRunes using progressively tighter bounds while
// prioritizing the initial task prompt. Any truncation of the initial task prompt, a distinct
// opening prompt, or the overall summary is marked explicitly in the text with a recovery hint
// and returned as extra gaps so the persisted MissingSources stays aligned with the summary.
func RenderSnapshot(data prompts.TodoContextHandoff, initialPromptSource, transcriptSource string, preserveOpeningTurn bool) (string, []prompts.TodoContextGap) {
	initialHint := strings.TrimSpace(initialPromptSource)
	if initialHint == "" {
		initialHint = todoNotesSourceHint(data.TodoID)
	}
	transcriptHint := strings.TrimSpace(transcriptSource)
	if transcriptHint == "" {
		transcriptHint = TranscriptSourceHint(data.SourceMachine, data.SourceSession)
	}

	var rendered string
	var lastGaps []prompts.TodoContextGap
	for _, level := range renderLevels {
		part := data
		var levelGaps []prompts.TodoContextGap

		part.Request, _ = ClipTurn(data.Request, level.requestCap)
		if data.InitialPrompt != "" {
			if data.Request != "" && data.InitialPrompt == data.Request && part.Request == data.Request {
				part.InitialPrompt = ""
			} else {
				clipped, kept, total, cut := ClipWithNotice(data.InitialPrompt, level.initialPromptCap, initialHint)
				part.InitialPrompt = clipped
				if cut {
					levelGaps = append(levelGaps, prompts.TodoContextGap{
						Source: "initial_prompt",
						Reason: fmt.Sprintf("initial task prompt truncated to %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor", kept, total, initialHint),
					})
				}
			}
		}

		part.Decisions = tailSlice(data.Decisions, level.decisionCap)
		part.Files = tailSlice(data.Files, level.fileCap)
		part.Commands = tailSlice(data.Commands, level.cmdCap)
		part.Failed = tailSlice(data.Failed, level.cmdCap)
		part.RecentTurns, levelGaps = selectAndClipTurns(data.RecentTurns, preserveOpeningTurn, level, transcriptHint, levelGaps)
		part.DiffFiles = tailSlice(data.DiffFiles, level.diffFileCap)
		part.DiffTruncated = data.DiffTruncated || len(part.DiffFiles) < len(data.DiffFiles)
		if len(levelGaps) > 0 {
			gaps := make([]prompts.TodoContextGap, 0, len(data.MissingSources)+len(levelGaps))
			gaps = append(gaps, data.MissingSources...)
			gaps = append(gaps, levelGaps...)
			part.MissingSources = gaps
		}

		rendered = prompts.RenderTodoContextHandoff(part)
		lastGaps = levelGaps
		if utf8.RuneCountInString(rendered) <= MaxSummaryRunes {
			return rendered, levelGaps
		}
	}

	rendered = strings.ToValidUTF8(rendered, "")
	total := utf8.RuneCountInString(rendered)
	marker := fmt.Sprintf(
		"\n[truncated: handoff summary exceeded %d-rune cap (%d runes); read full details from %s or ask the supervisor via report_to_supervisor]\n%s",
		MaxSummaryRunes, total, initialHint, handoffEndMarker,
	)
	budget := max(MaxSummaryRunes-utf8.RuneCountInString(marker), 0)
	out := textfmt.Cut(rendered, budget) + marker
	if utf8.RuneCountInString(out) > MaxSummaryRunes {
		out = textfmt.Cut(out, MaxSummaryRunes)
	}
	gaps := append(slices.Clone(lastGaps), prompts.TodoContextGap{
		Source: "summary",
		Reason: fmt.Sprintf("handoff summary truncated to %d of %d runes; read full details from %s or ask the supervisor via report_to_supervisor", MaxSummaryRunes, total, initialHint),
	})
	return out, gaps
}

func selectAndClipTurns(turns []prompts.TodoContextTurn, preserveOpening bool, level renderLevel, transcriptHint string, gaps []prompts.TodoContextGap) ([]prompts.TodoContextTurn, []prompts.TodoContextGap) {
	if len(turns) == 0 || level.turnCount <= 0 {
		return nil, gaps
	}
	var selected []prompts.TodoContextTurn
	keptOpening := false
	switch {
	case len(turns) <= level.turnCount:
		selected = turns
		keptOpening = preserveOpening
	case preserveOpening && level.turnCount >= 2 && len(turns) > 1:
		selected = make([]prompts.TodoContextTurn, 0, level.turnCount)
		selected = append(selected, turns[0])
		selected = append(selected, tailSlice(turns[1:], level.turnCount-1)...)
		keptOpening = true
	default:
		selected = tailSlice(turns, level.turnCount)
	}

	out := make([]prompts.TodoContextTurn, 0, len(selected))
	for i, t := range selected {
		if i == 0 && keptOpening {
			clipped, kept, total, cut := ClipWithNotice(t.Text, level.openingTurnCap, transcriptHint)
			if cut {
				gaps = append(gaps, prompts.TodoContextGap{
					Source: "initial_turn",
					Reason: fmt.Sprintf("predecessor opening prompt truncated to %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor", kept, total, transcriptHint),
				})
			}
			out = append(out, prompts.TodoContextTurn{Speaker: t.Speaker, Text: clipped})
			continue
		}
		clipped, _ := ClipTurn(t.Text, level.turnCap)
		out = append(out, prompts.TodoContextTurn{Speaker: t.Speaker, Text: clipped})
	}
	return out, gaps
}

// ClipWithNotice returns s unchanged (after valid UTF-8 normalization) when its rune count is
// at most maxRunes. Otherwise it cuts s on a UTF-8 rune boundary and appends an explicit
// truncation notice including sourceHint, keeping total runes strictly <= maxRunes.
func ClipWithNotice(s string, maxRunes int, sourceHint string) (text string, kept int, total int, truncated bool) {
	s = strings.ToValidUTF8(s, "")
	total = utf8.RuneCountInString(s)
	if maxRunes <= 0 {
		return "", 0, total, total > 0
	}
	if total <= maxRunes {
		return s, total, total, false
	}
	hint := strings.TrimSpace(sourceHint)
	if hint == "" {
		hint = "the original to-do notes"
	}
	noticeFor := func(n int) string {
		return fmt.Sprintf("\n[truncated: showing first %d of %d runes; read full text from %s or ask the supervisor via report_to_supervisor]", n, total, hint)
	}
	avail := maxRunes - utf8.RuneCountInString(noticeFor(maxRunes))
	if avail <= 0 {
		shortNotice := fmt.Sprintf("[truncated: %d runes omitted]", total)
		return textfmt.Cut(shortNotice, maxRunes), 0, total, true
	}
	notice := noticeFor(avail)
	avail = maxRunes - utf8.RuneCountInString(notice)
	if avail <= 0 {
		shortNotice := fmt.Sprintf("[truncated: %d runes omitted]", total)
		return textfmt.Cut(shortNotice, maxRunes), 0, total, true
	}
	head := textfmt.Cut(s, avail)
	kept = utf8.RuneCountInString(head)
	notice = noticeFor(kept)
	return head + notice, kept, total, true
}

// ClipTurn returns s unchanged when its rune count is at most maxRunes; otherwise it cuts s on
// a UTF-8 rune boundary and appends a compact explicit truncation marker fitting within maxRunes.
func ClipTurn(s string, maxRunes int) (string, bool) {
	s = strings.ToValidUTF8(s, "")
	total := utf8.RuneCountInString(s)
	if maxRunes <= 0 {
		return "", total > 0
	}
	if total <= maxRunes {
		return s, false
	}
	markerFor := func(n int) string {
		return fmt.Sprintf("… [truncated: %d of %d runes]", n, total)
	}
	avail := maxRunes - utf8.RuneCountInString(markerFor(maxRunes))
	if avail <= 0 {
		return textfmt.Clip(s, maxRunes), true
	}
	marker := markerFor(avail)
	avail = maxRunes - utf8.RuneCountInString(marker)
	if avail <= 0 {
		return textfmt.Clip(s, maxRunes), true
	}
	head := textfmt.Cut(s, avail)
	kept := utf8.RuneCountInString(head)
	return head + markerFor(kept), true
}

// ExtractTranscript extracts touched files, commands, failed checks, and cleaned turns from
// predecessor transcript items, stripping system reminders, inline image data URIs, injected
// Persona context wrappers, and nested prior to-do handoff blocks.
func ExtractTranscript(items []proto.Item) (files, commands, failed []string, turns []prompts.TodoContextTurn) {
	fileSeen := map[string]bool{}
	cmdIdx := map[string]int{}
	fileTools := map[string]bool{
		"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
		"apply_patch": true, "str_replace_editor": true,
	}
	cmdTools := map[string]bool{
		"Bash": true, "shell": true, "exec_command": true, "local_shell": true,
	}
	for _, it := range items {
		switch {
		case it.Role == "user" && it.Kind == proto.KindText:
			txt := strings.TrimSpace(CleanText(stripPriorTodoHandoff(transcript.StripInjected(it.Text))))
			if txt == "" {
				continue
			}
			speaker := "user"
			if it.From != "" {
				speaker = "agent:" + textfmt.Clip(textfmt.OneLine(it.From), 40)
			} else if prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
				speaker = "persona"
			}
			turns = append(turns, prompts.TodoContextTurn{Speaker: speaker, Text: txt})
		case it.Role == "assistant" && it.Kind == proto.KindText:
			txt := strings.TrimSpace(CleanText(it.Text))
			if txt == "" {
				continue
			}
			turns = append(turns, prompts.TodoContextTurn{Speaker: "assistant", Text: txt})
		case it.Role == "assistant" && it.Kind == proto.KindToolUse && (fileTools[it.ToolName] || cmdTools[it.ToolName]):
			var input map[string]any
			if json.Unmarshal(it.ToolInput, &input) != nil {
				continue
			}
			if fileTools[it.ToolName] {
				for _, key := range []string{"file_path", "path", "notebook_path"} {
					if p, _ := input[key].(string); p != "" && !fileSeen[p] {
						fileSeen[p] = true
						files = append(files, textfmt.Clip(textfmt.OneLine(p), 200))
					}
				}
				if it.ToolName == "apply_patch" {
					for _, key := range slices.Sorted(maps.Keys(input)) {
						if s, ok := input[key].(string); ok {
							for _, m := range patchRe.FindAllStringSubmatch(s, -1) {
								p := strings.TrimSpace(m[1])
								if p != "" && !fileSeen[p] {
									fileSeen[p] = true
									files = append(files, textfmt.Clip(textfmt.OneLine(p), 200))
								}
							}
						}
					}
				}
			} else if cmdTools[it.ToolName] {
				cmd := extractCommandInput(input)
				if cmd == "" {
					continue
				}
				if it.ToolUseID != "" {
					cmdIdx[it.ToolUseID] = len(commands)
				}
				commands = append(commands, textfmt.Clip(textfmt.OneLine(cmd), 140))
			}
		case it.Kind == proto.KindToolResult && it.ToolUseID != "":
			idx, ok := cmdIdx[it.ToolUseID]
			if !ok {
				continue
			}
			isErr := it.IsError || (it.Outcome != nil && it.Outcome.Status == proto.OutcomeFailed)
			exitCode := 0
			hasExit := false
			if it.Outcome != nil && it.Outcome.ExitCode != nil {
				exitCode, hasExit = *it.Outcome.ExitCode, true
				if exitCode != 0 {
					isErr = true
				}
			} else if m := exitRe.FindStringSubmatch(it.Text); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil {
					exitCode, hasExit = n, true
					if n != 0 {
						isErr = true
					}
				}
			}
			if hasExit {
				commands[idx] = fmt.Sprintf("%s (exit %d)", commands[idx], exitCode)
			} else if isErr {
				commands[idx] += " (failed)"
			}
			if isErr {
				if m := failRe.FindStringSubmatch(it.Text); m != nil {
					failed = append(failed, textfmt.Clip(textfmt.OneLine(commands[idx]+" -> FAIL "+m[1]), 180))
				} else {
					failed = append(failed, commands[idx])
				}
			}
		}
	}
	return files, commands, failed, turns
}

// CleanText strips system reminders, inline image data URIs, trailing line whitespace, and
// invalid UTF-8 bytes while preserving multi-line formatting.
func CleanText(s string) string {
	s = strings.ToValidUTF8(s, "")
	if strings.Contains(s, "<system-reminder") {
		s = reminderRe.ReplaceAllString(s, "")
	}
	if strings.Contains(s, ";base64,") {
		s = dataURIRe.ReplaceAllString(s, "[image]")
	}
	var b bytes.Buffer
	for _, line := range strings.Split(s, "\n") {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.TrimRight(line, " \t\r"))
	}
	return strings.TrimSpace(b.String())
}

func stripPriorTodoHandoff(s string) string {
	for {
		start := strings.Index(s, handoffStartMarker)
		if start < 0 {
			return s
		}
		endRel := strings.Index(s[start:], handoffEndMarker)
		if endRel < 0 {
			return s
		}
		end := start + endRel + len(handoffEndMarker)
		s = strings.TrimSpace(s[:start] + "\n" + s[end:])
	}
}

var runtimeTrailerPrefixes = func() []string {
	raw := []string{
		"<workspace_repositories>",
		"Continue the existing to-do ",
		"Persona task handoffs:",
		"Keep hub credentials private.",
		firstNonEmptyLine(prompts.RenderWorkspaceRepositories("[]", "")),
		firstNonEmptyLine(prompts.RenderWorkspaceRepositories("[]", "English")),
		firstNonEmptyLine(prompts.RenderReadonlyTaskConstraint("")),
		firstNonEmptyLine(prompts.RenderReadonlyTaskConstraint("English")),
		firstNonEmptyLine(prompts.RenderPlanFirstTaskConstraint()),
		firstNonEmptyLine(prompts.RenderTaskDoneWhen([]string{"x"})),
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}()

func turnDuplicatesInitial(turnText, initial string) bool {
	turn := strings.TrimSpace(turnText)
	init := strings.TrimSpace(initial)
	if init == "" || turn == "" {
		return false
	}
	for _, mode := range agentprompt.AgyModes {
		if after, ok := strings.CutPrefix(turn, "/"+mode+" "); ok {
			turn = strings.TrimSpace(after)
			break
		}
	}
	if turn == init {
		return true
	}
	if !strings.HasPrefix(turn, init) {
		return false
	}
	rest := strings.TrimSpace(turn[len(init):])
	if rest == "" {
		return true
	}
	if strings.Contains(firstTwoLines(rest), "<workspace_repositories>") {
		return true
	}
	for _, prefix := range runtimeTrailerPrefixes {
		if strings.HasPrefix(rest, prefix) {
			return true
		}
	}
	return false
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstTwoLines(s string) string {
	lines := strings.SplitN(s, "\n", 3)
	if len(lines) > 2 {
		lines = lines[:2]
	}
	return strings.Join(lines, "\n")
}

func tailSlice[T any](s []T, maxLen int) []T {
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}

func extractCommandInput(input map[string]any) string {
	for _, key := range []string{"command", "cmd"} {
		switch v := input[key].(type) {
		case string:
			return v
		case []any:
			var argv []string
			for _, a := range v {
				if s, ok := a.(string); ok {
					argv = append(argv, s)
				}
			}
			if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
				return argv[2]
			}
			return strings.Join(argv, " ")
		}
	}
	return ""
}
