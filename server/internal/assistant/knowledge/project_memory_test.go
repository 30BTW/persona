package knowledge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestResolveProjectMemoryMode(t *testing.T) {
	cases := []struct {
		name      string
		requested string
		skip      bool
		slim      bool
		want      string
	}{
		{"default non-slim", "", false, false, ProjectMemoryModeFull},
		{"default slim", "", false, true, ProjectMemoryModeIndex},
		{"skip overrides full", "full", true, false, ProjectMemoryModeNone},
		{"skip overrides slim", "index", true, true, ProjectMemoryModeNone},
		{"explicit full overrides slim", "full", false, true, ProjectMemoryModeFull},
		{"explicit index overrides non-slim", "index", false, false, ProjectMemoryModeIndex},
		{"explicit none", "none", false, false, ProjectMemoryModeNone},
		{"case and whitespace", "  FULL ", false, true, ProjectMemoryModeFull},
		{"unknown falls back to slim", "bogus", false, true, ProjectMemoryModeIndex},
		{"unknown falls back to non-slim", "bogus", false, false, ProjectMemoryModeFull},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveProjectMemoryMode(tc.requested, tc.skip, tc.slim); got != tc.want {
				t.Fatalf("ResolveProjectMemoryMode(%q, %v, %v) = %q, want %q", tc.requested, tc.skip, tc.slim, got, tc.want)
			}
		})
	}
}

func TestRenderProjectBackgroundProgressiveIndexAndFullParity(t *testing.T) {
	c := newKBService(t, newFakeHub())
	st, err := kb.NewStore(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{
		Slug:    "atlas",
		Name:    "Atlas",
		Kind:    "long",
		Status:  "active",
		OneLine: "Unified routing core for self-hosted hubs.",
	}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	longSummary := "LONG_SUMMARY_MARKER " + strings.Repeat("Architecture detail line. ", 90)
	if err := st.PutSummary(kb.KindProject, proj.Slug, longSummary); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
			ID: fmt.Sprintf("out-%d", i), Type: kb.ProjectMemoryOutcome,
			Conclusion: fmt.Sprintf("HISTORICAL_OUTCOME_%d", i), Verification: kb.ProjectMemoryAccepted,
			RecordedAt: fmt.Sprintf("2026-12-0%dT01:00:00Z", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 4; i++ {
		if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
			ID: fmt.Sprintf("dec-%d", i), Type: kb.ProjectMemoryDecision,
			Question: "Shared protocol?", Decision: fmt.Sprintf("PROJECT_DECISION_%d", i), Reason: "Consistency",
			Verification: kb.ProjectMemoryAccepted, RecordedAt: fmt.Sprintf("2026-12-0%dT02:00:00Z", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Mix verified (accepted/owner) and unverified (agent_reported) pitfalls.
	for _, r := range []kb.ProjectMemoryRecord{
		{ID: "pit-verified-1", Type: kb.ProjectMemoryPitfall, Conclusion: "VERIFIED_PITFALL_OLD", Verification: kb.ProjectMemoryAccepted, RecordedAt: "2026-12-01T03:00:00Z"},
		{ID: "pit-verified-2", Type: kb.ProjectMemoryPitfall, Conclusion: "VERIFIED_PITFALL_OWNER", Verification: kb.ProjectMemoryOwner, RecordedAt: "2026-12-02T03:00:00Z"},
		{ID: "pit-verified-3", Type: kb.ProjectMemoryPitfall, Conclusion: "VERIFIED_PITFALL_NEWEST", Verification: kb.ProjectMemoryAccepted, RecordedAt: "2026-12-03T03:00:00Z"},
		{ID: "pit-verified-4", Type: kb.ProjectMemoryPitfall, Conclusion: "VERIFIED_PITFALL_FOURTH", Verification: kb.ProjectMemoryAccepted, RecordedAt: "2026-12-04T03:00:00Z"},
		{ID: "pit-unverified", Type: kb.ProjectMemoryPitfall, Conclusion: "UNVERIFIED_PITFALL_NOISE", Verification: kb.ProjectMemoryAgentReported, RecordedAt: "2026-12-05T03:00:00Z"},
	} {
		if err := e.AppendProjectMemory(proj.Slug, r); err != nil {
			t.Fatal(err)
		}
	}

	// Publish agent-notes.md so WorkerLookup advertises kb_agent_read.
	write := platformtest.ArchiveWriter(c.Dir())
	write(t, "projects/atlas/agent-notes.md", "Shared published rules")

	ext := []prompts.ExtensionContext{{Name: "Guard", Text: "EXTENSION_CONTEXT_MARKER"}}

	for _, lang := range []string{"English", "", "日本語"} {
		full := c.RenderProjectBackground(e, proj, lang, ext, true, true, false)
		slim := c.RenderProjectBackground(e, proj, lang, ext, true, true, true)

		if len(slim)*2 >= len(full) {
			t.Fatalf("lang=%q: expected slim (%d B) to be less than half of full (%d B)", lang, len(slim), len(full))
		}
		// Full mode retains long summary, historical outcomes, project decisions, and unverified pitfall.
		for _, want := range []string{"LONG_SUMMARY_MARKER", "HISTORICAL_OUTCOME_5", "PROJECT_DECISION_4", "UNVERIFIED_PITFALL_NOISE", "EXTENSION_CONTEXT_MARKER"} {
			if !strings.Contains(full, want) {
				t.Fatalf("lang=%q: full mode missing %q:\n%s", lang, want, full)
			}
		}
		// Slim index mode omits full summary, historical outcomes, project decisions, unverified pitfalls, and 4th older verified pitfall.
		for _, forbidden := range []string{"LONG_SUMMARY_MARKER", "HISTORICAL_OUTCOME_5", "PROJECT_DECISION_4", "UNVERIFIED_PITFALL_NOISE", "VERIFIED_PITFALL_OLD", "kb_get", "kb_search"} {
			if strings.Contains(slim, forbidden) {
				t.Fatalf("lang=%q: slim mode must omit %q:\n%s", lang, forbidden, slim)
			}
		}
		// Slim index mode retains OneLine, top 3 verified pitfalls, index counts, WorkerLookup, and extension context.
		for _, want := range []string{
			proj.OneLine,
			"VERIFIED_PITFALL_FOURTH",
			"VERIFIED_PITFALL_NEWEST",
			"VERIFIED_PITFALL_OWNER",
			"atlas",
			"4",
			"5",
			"kb_agent_search",
			`kb_agent_read {"path":"projects/atlas/agent-notes.md"}`,
			"EXTENSION_CONTEXT_MARKER",
		} {
			if !strings.Contains(slim, want) {
				t.Fatalf("lang=%q: slim mode missing %q:\n%s", lang, want, slim)
			}
		}
	}
}

func TestRenderProjectBackgroundSlimSummaryFallbackAndUnpublishedNote(t *testing.T) {
	c := newKBService(t, newFakeHub())
	st, err := kb.NewStore(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{Slug: "beacon", Name: "Beacon", Kind: "short", Status: "active"} // empty OneLine
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	longSummary := strings.Repeat("S", 420)
	if err := st.PutSummary(kb.KindProject, proj.Slug, longSummary); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
		ID: "dec-1", Type: kb.ProjectMemoryDecision, Question: "Mode?", Decision: "Fast", Verification: kb.ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}

	got := c.RenderProjectBackground(e, proj, "English", nil, false, false, true)
	if strings.Contains(got, strings.Repeat("S", 301)) {
		t.Fatalf("slim summary fallback exceeded 300-rune ceiling:\n%s", got)
	}
	if !strings.Contains(got, strings.Repeat("S", 299)+"…") {
		t.Fatalf("slim summary fallback missing bounded ellipsis prefix:\n%s", got)
	}
	if !strings.Contains(got, "full project summary available") || !strings.Contains(got, "1 active decisions") {
		t.Fatalf("slim summary fallback missing index details:\n%s", got)
	}
	if strings.Contains(got, "kb_agent_read") || strings.Contains(got, "agent-notes.md") {
		t.Fatalf("unpublished project must not advertise kb_agent_read:\n%s", got)
	}
}

func TestRenderLegacyProjectProgressiveIndex(t *testing.T) {
	c := newKBService(t, newFakeHub())
	st, err := kb.NewStore(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{Slug: "harbor", Name: "Harbor", OneLine: "Container sync helper."}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSummary(kb.KindProject, proj.Slug, "Detailed legacy summary"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		if err := st.AppendLog(proj.Slug, at.Add(time.Duration(i)*time.Minute), kb.TodoLogSource+kb.TodoLogTitle(fmt.Sprintf("Task %d", i)), kb.TodoOutcomePrefix+fmt.Sprintf("LEGACY_OUTCOME_%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	full := c.RenderProjectBackground(e, proj, "English", nil, false, false, false)
	slim := c.RenderProjectBackground(e, proj, "English", nil, false, false, true)
	if !strings.Contains(full, "LEGACY_OUTCOME_3") {
		t.Fatalf("legacy full mode missing outcome:\n%s", full)
	}
	if strings.Contains(slim, "LEGACY_OUTCOME_3") || strings.Contains(slim, "Detailed legacy summary") {
		t.Fatalf("legacy slim mode must not dump outcomes or full summary:\n%s", slim)
	}
	for _, want := range []string{"Container sync helper.", "harbor", "3 recent finished tasks", "full project summary available", "kb_agent_search"} {
		if !strings.Contains(slim, want) {
			t.Fatalf("legacy slim mode missing %q:\n%s", want, slim)
		}
	}
	if strings.Contains(slim, "kb_agent_read") {
		t.Fatalf("legacy slim mode advertised kb_agent_read without published agent-notes.md:\n%s", slim)
	}
}

func TestRenderProjectMemorySlimUnverifiedOnlyYieldsEmpty(t *testing.T) {
	c := newKBService(t, newFakeHub())
	st, err := kb.NewStore(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{Slug: "quiet", Name: "Quiet"}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
		ID: "pit-only-unverified", Type: kb.ProjectMemoryPitfall, Conclusion: "Unverified chatter",
		Verification: kb.ProjectMemoryAgentReported,
	}); err != nil {
		t.Fatal(err)
	}
	if got := c.RenderProjectBackground(e, proj, "English", nil, false, false, true); got != "" {
		t.Fatalf("expected empty block when no overview, verified pitfalls, or indexed records exist, got:\n%s", got)
	}
}
