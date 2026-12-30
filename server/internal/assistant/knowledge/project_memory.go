package knowledge

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ProjectMemoryMode is the closed set of Turn-1 project memory disclosure modes.
// Its zero value is unset (deferring to the slim/non-slim default). Any unrecognized
// value decoded from persisted data or a newer peer becomes ProjectMemoryModeUnknown
// rather than silently collapsing into a real mode.
type ProjectMemoryMode struct{ name string }

var (
	// ProjectMemoryModeUnset defers Turn-1 project memory disclosure to the slim/non-slim default.
	ProjectMemoryModeUnset = ProjectMemoryMode{}
	// ProjectMemoryModeFull renders the full bounded project summary, recent outcomes, effective decisions, and pitfalls.
	ProjectMemoryModeFull = ProjectMemoryMode{name: "full"}
	// ProjectMemoryModeIndex renders a compact progressive-disclosure index (one-line overview, verified pitfalls,
	// and an on-demand WorkerLookup index line) for slim workers.
	ProjectMemoryModeIndex = ProjectMemoryMode{name: "index"}
	// ProjectMemoryModeNone omits automatic project and direction background completely.
	ProjectMemoryModeNone = ProjectMemoryMode{name: "none"}
	// ProjectMemoryModeUnknown represents an unrecognized mode decoded from persisted or newer-peer data.
	ProjectMemoryModeUnknown = ProjectMemoryMode{name: "unknown"}
)

const (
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

// ParseProjectMemoryMode decodes a supported mode without turning unknown values into a real mode.
// Empty or whitespace-only input decodes to ProjectMemoryModeUnset with ok=true.
func ParseProjectMemoryMode(raw string) (ProjectMemoryMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ProjectMemoryModeUnset, true
	case "full":
		return ProjectMemoryModeFull, true
	case "index":
		return ProjectMemoryModeIndex, true
	case "none":
		return ProjectMemoryModeNone, true
	default:
		return ProjectMemoryModeUnknown, false
	}
}

func (m ProjectMemoryMode) String() string { return m.name }

// IsZero lets encoding/json omit unset values via omitzero to preserve the legacy wire shape.
func (m ProjectMemoryMode) IsZero() bool { return m.name == "" }

// Validate rejects unknown or malformed modes on fresh planning or edit inputs.
func (m ProjectMemoryMode) Validate() error {
	switch m {
	case ProjectMemoryModeUnset, ProjectMemoryModeFull, ProjectMemoryModeIndex, ProjectMemoryModeNone:
		return nil
	default:
		return errors.New(`project_memory_mode must be empty, "index", "full", or "none"`)
	}
}

func (m ProjectMemoryMode) MarshalJSON() ([]byte, error) { return json.Marshal(m.name) }

func (m *ProjectMemoryMode) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		*m = ProjectMemoryModeUnset
		return nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	parsed, _ := ParseProjectMemoryMode(text)
	*m = parsed
	return nil
}

// ApplyProjectMemoryModeEdit validates and applies a non-zero card edit to dst.
func ApplyProjectMemoryModeEdit(dst *ProjectMemoryMode, edit ProjectMemoryMode) error {
	if edit.IsZero() {
		return nil
	}
	if err := edit.Validate(); err != nil {
		return err
	}
	*dst = edit
	return nil
}

// ResolveProjectMemoryMode resolves a typed Turn-1 project memory disclosure mode exhaustively.
// skipProjectMemory always resolves to ProjectMemoryModeNone; explicit known modes override the slim default;
// ProjectMemoryModeUnset selects index under slim and full otherwise; ProjectMemoryModeUnknown stays unknown.
func ResolveProjectMemoryMode(requested ProjectMemoryMode, skipProjectMemory, slim bool) ProjectMemoryMode {
	if skipProjectMemory {
		return ProjectMemoryModeNone
	}
	switch requested {
	case ProjectMemoryModeNone:
		return ProjectMemoryModeNone
	case ProjectMemoryModeIndex:
		return ProjectMemoryModeIndex
	case ProjectMemoryModeFull:
		return ProjectMemoryModeFull
	case ProjectMemoryModeUnset:
		if slim {
			return ProjectMemoryModeIndex
		}
		return ProjectMemoryModeFull
	default:
		return ProjectMemoryModeUnknown
	}
}

// ProjectMemoryDispatchBehavior maps a resolved ProjectMemoryMode to whether automatic project/direction background
// should be included and whether to render the slim progressive index. ProjectMemoryModeUnknown fails closed by
// omitting automatic disclosure rather than silently falling back to full or index disclosure.
func ProjectMemoryDispatchBehavior(mode ProjectMemoryMode) (include, slimIndex bool) {
	switch mode {
	case ProjectMemoryModeFull:
		return true, false
	case ProjectMemoryModeIndex:
		return true, true
	case ProjectMemoryModeNone:
		return false, false
	default:
		return false, false
	}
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
	memory, ok := e.ProjectMemoryForDispatchBounded(p.Slug, projectIndexScanCap, projectIndexScanCap, projectIndexScanCap, projectIndexScanCap)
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
