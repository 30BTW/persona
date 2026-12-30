package knowledge

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// ProjectMemoryModeFull renders the full bounded project summary, recent outcomes, effective decisions, and pitfalls.
	ProjectMemoryModeFull = "full"
	// ProjectMemoryModeIndex renders a compact progressive-disclosure index (one-line overview, verified pitfalls,
	// and an on-demand WorkerLookup index line) for slim workers.
	ProjectMemoryModeIndex = "index"
	// ProjectMemoryModeNone omits automatic project and direction background completely.
	ProjectMemoryModeNone = "none"

	projectOutcomesMost      = 5
	projectDecisionsMost     = 5
	projectPitfallsMost      = 3
	projectSummaryShortRunes = 1500
	projectSummaryLongRunes  = 2500
	projectSlimSummaryRunes  = 300
	projectSlimPitfallRunes  = 240
	// projectIndexScanCap bounds memory.jsonl / log.md tail inspection when counting available records and locating
	// verified pitfalls for progressive index disclosure.
	projectIndexScanCap = 50
)

// ResolveProjectMemoryMode returns "none", "index", or "full" for a worker's Turn-1 project memory disclosure.
// skipProjectMemory always wins; an explicit valid mode overrides the slim default; otherwise slim defaults to
// "index" and non-slim defaults to "full".
func ResolveProjectMemoryMode(requested string, skipProjectMemory, slim bool) string {
	if skipProjectMemory {
		return ProjectMemoryModeNone
	}
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case ProjectMemoryModeNone:
		return ProjectMemoryModeNone
	case ProjectMemoryModeIndex:
		return ProjectMemoryModeIndex
	case ProjectMemoryModeFull:
		return ProjectMemoryModeFull
	}
	if slim {
		return ProjectMemoryModeIndex
	}
	return ProjectMemoryModeFull
}

// ProjectSummaryRunes returns the full-mode rune ceiling for a project's summary.md.
func ProjectSummaryRunes(p *kb.Project) int {
	if p != nil && p.Kind == "long" {
		return projectSummaryLongRunes
	}
	return projectSummaryShortRunes
}

// IsVerifiedProjectMemory reports whether a project memory record was supervisor-accepted or owner-verified.
func IsVerifiedProjectMemory(r kb.ProjectMemoryRecord) bool {
	return r.Verification == kb.ProjectMemoryAccepted || r.Verification == kb.ProjectMemoryOwner
}

// RenderProjectBackground renders a project's Turn-1 background block (modern memory.jsonl or legacy log.md fallback)
// using WorkerLookup guidance from #49321. When slimIndex is true, it emits progressive index disclosure instead of
// full summaries and historical outcome/decision lists.
func (c *Component) RenderProjectBackground(e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext, memoryOn, backgroundOn, slimIndex bool) string {
	if e == nil || p == nil {
		return ""
	}
	lookup := c.WorkerLookup(p.Slug, memoryOn, backgroundOn)
	if block := RenderProjectMemory(e, p, language, extensions, lookup, slimIndex); block != "" {
		return block
	}
	return RenderLegacyProject(e, p, language, extensions, lookup, slimIndex)
}

// RenderProjectMemory renders a project backed by usable memory.jsonl records. When slimIndex is false it preserves
// the exact full rendering; when slimIndex is true it emits a concise overview, verified pitfalls only, and an
// on-demand index line referencing lookup.
func RenderProjectMemory(e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext, lookup prompts.WorkerLookup, slimIndex bool) string {
	if e == nil || p == nil {
		return ""
	}
	if slimIndex {
		return renderSlimProjectMemory(e, p, language, extensions, lookup)
	}
	memory, ok := e.ProjectMemoryForDispatch(p.Slug, projectOutcomesMost, projectDecisionsMost, projectPitfallsMost)
	if !ok {
		return ""
	}
	d := prompts.TodoProjectMemory{
		Language:   language,
		Lookup:     lookup,
		Name:       prompts.ContextItem(textfmt.OneLine(p.Name)),
		Owner:      e.Owner,
		Summary:    e.Store.ProjectSummary(p.Slug, ProjectSummaryRunes(p)),
		Extensions: extensions,
	}
	if strings.TrimSpace(d.Summary) == "" {
		d.Summary = prompts.ContextItem(textfmt.OneLine(p.OneLine))
	}
	for _, r := range memory.Outcomes {
		verification, unaccepted := memoryVerification(r)
		d.Outcomes = append(d.Outcomes, prompts.TodoProjectMemoryOutcome{
			Text:         prompts.ContextItem(r.Conclusion),
			Links:        r.Links,
			When:         prompts.ContextItem(r.RecordedAt),
			Verification: prompts.ContextItem(verification),
			Unaccepted:   unaccepted,
		})
	}
	for _, r := range memory.Decisions {
		verification, unaccepted := memoryVerification(r)
		d.Decisions = append(d.Decisions, prompts.TodoProjectMemoryDecision{
			ID:           prompts.ContextItem(r.ID),
			Question:     prompts.ContextItem(r.Question),
			Choice:       prompts.ContextItem(r.Decision),
			Reason:       prompts.ContextItem(r.Reason),
			When:         prompts.ContextItem(r.RecordedAt),
			Verification: prompts.ContextItem(verification),
			Unaccepted:   unaccepted,
		})
	}
	for _, r := range memory.Pitfalls {
		verification, unaccepted := memoryVerification(r)
		d.Pitfalls = append(d.Pitfalls, prompts.TodoProjectMemoryPitfall{
			Text:         prompts.ContextItem(r.Conclusion),
			When:         prompts.ContextItem(r.RecordedAt),
			Verification: prompts.ContextItem(verification),
			Unaccepted:   unaccepted,
		})
	}
	return prompts.RenderTodoProjectMemory(d)
}

func renderSlimProjectMemory(e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext, lookup prompts.WorkerLookup) string {
	memory, ok := e.ProjectMemoryForDispatch(p.Slug, projectIndexScanCap, projectIndexScanCap, projectIndexScanCap)
	if !ok {
		return ""
	}
	overview, hasFullSummary := slimProjectOverview(e, p)
	d := prompts.TodoProjectMemory{
		Language:        language,
		Lookup:          lookup,
		Name:            prompts.ContextItem(textfmt.OneLine(p.Name)),
		Owner:           e.Owner,
		Summary:         overview,
		Extensions:      extensions,
		IndexOnly:       true,
		Slug:            prompts.ContextItem(textfmt.OneLine(p.Slug)),
		ActiveDecisions: len(memory.Decisions),
		RecentOutcomes:  len(memory.Outcomes),
		HasFullSummary:  hasFullSummary,
	}
	for _, r := range memory.Pitfalls {
		if !IsVerifiedProjectMemory(r) {
			continue
		}
		verification, unaccepted := memoryVerification(r)
		d.Pitfalls = append(d.Pitfalls, prompts.TodoProjectMemoryPitfall{
			Text:         prompts.ContextItem(clipRunesWithEllipsis(textfmt.OneLine(r.Conclusion), projectSlimPitfallRunes)),
			When:         prompts.ContextItem(r.RecordedAt),
			Verification: prompts.ContextItem(verification),
			Unaccepted:   unaccepted,
		})
		if len(d.Pitfalls) == projectPitfallsMost {
			break
		}
	}
	return prompts.RenderTodoProjectMemory(d)
}

// RenderLegacyProject renders a project without usable memory.jsonl records. When slimIndex is false it preserves
// the exact legacy OneLine + recent outcomes rendering; when slimIndex is true it emits a concise overview and
// on-demand index counts instead of eagerly listing past tasks.
func RenderLegacyProject(e *kb.Engine, p *kb.Project, language string, extensions []prompts.ExtensionContext, lookup prompts.WorkerLookup, slimIndex bool) string {
	if e == nil || p == nil {
		return ""
	}
	if slimIndex {
		overview, hasFullSummary := slimProjectOverview(e, p)
		outcomes := e.Store.TodoOutcomes(p.Slug, projectIndexScanCap)
		return prompts.RenderTodoProject(prompts.TodoProject{
			Language:       language,
			Lookup:         lookup,
			Name:           prompts.ContextItem(textfmt.OneLine(p.Name)),
			OneLine:        overview,
			Extensions:     extensions,
			IndexOnly:      true,
			Slug:           prompts.ContextItem(textfmt.OneLine(p.Slug)),
			RecentOutcomes: len(outcomes),
			HasFullSummary: hasFullSummary,
		})
	}
	d := prompts.TodoProject{
		Language:   language,
		Lookup:     lookup,
		Name:       prompts.ContextItem(textfmt.OneLine(p.Name)),
		OneLine:    prompts.ContextItem(textfmt.OneLine(p.OneLine)),
		Extensions: extensions,
	}
	for _, o := range e.Store.TodoOutcomes(p.Slug, projectOutcomesMost) {
		d.Outcomes = append(d.Outcomes, prompts.TodoProjectOutcome{
			When:  o.When,
			Title: prompts.ContextItem(o.Title),
			Text:  prompts.ContextItem(o.Text),
		})
	}
	return prompts.RenderTodoProject(d)
}

// slimProjectOverview returns a single-line overview capped at projectSlimSummaryRunes runes (preferring p.OneLine
// and falling back to a bounded prefix of summary.md) along with whether fuller summary notes exist in summary.md.
func slimProjectOverview(e *kb.Engine, p *kb.Project) (overview string, hasFullSummary bool) {
	if oneLine := textfmt.OneLine(p.OneLine); oneLine != "" {
		hasFull := e.Store != nil && strings.TrimSpace(e.Store.ProjectSummary(p.Slug, 1)) != ""
		return prompts.ContextItem(clipRunesWithEllipsis(oneLine, projectSlimSummaryRunes)), hasFull
	}
	if e.Store == nil {
		return "", false
	}
	raw := e.Store.ProjectSummary(p.Slug, projectSlimSummaryRunes+1)
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	single := textfmt.OneLine(raw)
	clipped := clipRunesWithEllipsis(single, projectSlimSummaryRunes)
	truncated := utf8.RuneCountInString(single) > projectSlimSummaryRunes || strings.HasSuffix(raw, "…") || strings.Contains(raw, "\n")
	return prompts.ContextItem(clipped), truncated
}

func clipRunesWithEllipsis(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes-1])) + "…"
}

func memoryVerification(r kb.ProjectMemoryRecord) (string, bool) {
	verification := r.Verification
	if verification == "" {
		verification = kb.ProjectMemoryAgentReported
	}
	return verification, verification == kb.ProjectMemoryAgentReported
}
