package knowledge

import (
	"encoding/json"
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
		requested ProjectMemoryMode
		skip      bool
		slim      bool
		want      ProjectMemoryMode
	}{
		{"default non-slim", ProjectMemoryModeUnset, false, false, ProjectMemoryModeFull},
		{"default slim", ProjectMemoryModeUnset, false, true, ProjectMemoryModeIndex},
		{"skip overrides full", ProjectMemoryModeFull, true, false, ProjectMemoryModeNone},
		{"skip overrides slim", ProjectMemoryModeIndex, true, true, ProjectMemoryModeNone},
		{"skip overrides unknown", ProjectMemoryModeUnknown, true, false, ProjectMemoryModeNone},
		{"explicit full overrides slim", ProjectMemoryModeFull, false, true, ProjectMemoryModeFull},
		{"explicit index overrides non-slim", ProjectMemoryModeIndex, false, false, ProjectMemoryModeIndex},
		{"explicit none", ProjectMemoryModeNone, false, false, ProjectMemoryModeNone},
		{"unknown stays unknown under slim", ProjectMemoryModeUnknown, false, true, ProjectMemoryModeUnknown},
		{"unknown stays unknown under non-slim", ProjectMemoryModeUnknown, false, false, ProjectMemoryModeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveProjectMemoryMode(tc.requested, tc.skip, tc.slim); got != tc.want {
				t.Fatalf("ResolveProjectMemoryMode(%q, %v, %v) = %q, want %q", tc.requested, tc.skip, tc.slim, got, tc.want)
			}
		})
	}
}

func TestProjectMemoryModeClosedSetJSONAndValidation(t *testing.T) {
	type envelope struct {
		Mode ProjectMemoryMode `json:"project_memory_mode,omitzero"`
	}

	// Unset omits the JSON key to preserve the legacy wire shape.
	raw, err := json.Marshal(envelope{Mode: ProjectMemoryModeUnset})
	if err != nil || string(raw) != `{}` {
		t.Fatalf("unset mode changed legacy wire shape: %s, %v", raw, err)
	}

	// Valid modes parse case-insensitively and round-trip through JSON.
	for _, tc := range []struct {
		raw  string
		want ProjectMemoryMode
	}{
		{"", ProjectMemoryModeUnset},
		{"  FULL ", ProjectMemoryModeFull},
		{"index", ProjectMemoryModeIndex},
		{"None", ProjectMemoryModeNone},
	} {
		parsed, ok := ParseProjectMemoryMode(tc.raw)
		if !ok || parsed != tc.want {
			t.Fatalf("ParseProjectMemoryMode(%q) = (%q, %v), want (%q, true)", tc.raw, parsed, ok, tc.want)
		}
		if err := parsed.Validate(); err != nil {
			t.Fatalf("Validate(%q) failed: %v", parsed, err)
		}
	}

	var decoded envelope
	if err := json.Unmarshal([]byte(`{"project_memory_mode":"full"}`), &decoded); err != nil || decoded.Mode != ProjectMemoryModeFull {
		t.Fatalf("full mode JSON round-trip failed: %+v, %v", decoded, err)
	}
	if err := json.Unmarshal([]byte(`{"project_memory_mode":null}`), &decoded); err != nil || decoded.Mode != ProjectMemoryModeUnset {
		t.Fatalf("null mode should decode to unset: %+v, %v", decoded, err)
	}

	// Unknown or newer-peer values decode to explicit ProjectMemoryModeUnknown, fail Validate(),
	// and fail closed in ProjectMemoryDispatchBehavior (never falling back to full or index).
	for _, rawVal := range []string{"bogus", "future_v2", "unknown"} {
		if parsed, ok := ParseProjectMemoryMode(rawVal); ok || parsed != ProjectMemoryModeUnknown {
			t.Fatalf("ParseProjectMemoryMode(%q) = (%q, %v), want (unknown, false)", rawVal, parsed, ok)
		}
		var env envelope
		if err := json.Unmarshal([]byte(`{"project_memory_mode":"`+rawVal+`"}`), &env); err != nil {
			t.Fatalf("unmarshal %q failed: %v", rawVal, err)
		}
		if env.Mode != ProjectMemoryModeUnknown || env.Mode.IsZero() || env.Mode.String() != "unknown" {
			t.Fatalf("unrecognized value %q did not decode to unknown: %+v", rawVal, env.Mode)
		}
		if err := env.Mode.Validate(); err == nil {
			t.Fatalf("Validate must reject unknown value %q", rawVal)
		}
		if include, slimIndex := ProjectMemoryDispatchBehavior(env.Mode); include || slimIndex {
			t.Fatalf("unknown mode must fail closed (include=false, slimIndex=false), got (%v, %v)", include, slimIndex)
		}
	}

	// ApplyProjectMemoryModeEdit keeps dst on zero edit, updates on valid edit, and rejects unknown edits without mutating dst.
	dst := ProjectMemoryModeFull
	if err := ApplyProjectMemoryModeEdit(&dst, ProjectMemoryModeUnset); err != nil || dst != ProjectMemoryModeFull {
		t.Fatalf("zero edit mutated dst: dst=%q err=%v", dst, err)
	}
	if err := ApplyProjectMemoryModeEdit(&dst, ProjectMemoryModeUnknown); err == nil || dst != ProjectMemoryModeFull {
		t.Fatalf("unknown edit must error without mutating dst: dst=%q err=%v", dst, err)
	}
	if err := ApplyProjectMemoryModeEdit(&dst, ProjectMemoryModeNone); err != nil || dst != ProjectMemoryModeNone {
		t.Fatalf("valid edit did not apply: dst=%q err=%v", dst, err)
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

func TestRenderProjectMemorySlimRespectsTotalScanCap(t *testing.T) {
	c := newKBService(t, newFakeHub())
	st, err := kb.NewStore(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{Slug: "longlived", Name: "LongLived", OneLine: "Long-lived repo."}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	// Put a verified pitfall beyond the 50-record tail scan window, followed by 80 outcomes.
	if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
		ID: "pit-ancient", Type: kb.ProjectMemoryPitfall, Conclusion: "ANCIENT_PITFALL_BEYOND_CAP",
		Verification: kb.ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 80; i++ {
		if err := e.AppendProjectMemory(proj.Slug, kb.ProjectMemoryRecord{
			ID: fmt.Sprintf("out-%03d", i), Type: kb.ProjectMemoryOutcome,
			Conclusion: fmt.Sprintf("Outcome %d", i), Verification: kb.ProjectMemoryAccepted,
		}); err != nil {
			t.Fatal(err)
		}
	}

	slim := c.RenderProjectBackground(e, proj, "English", nil, false, false, true)
	if strings.Contains(slim, "ANCIENT_PITFALL_BEYOND_CAP") {
		t.Fatalf("slim index scanned past projectIndexScanCap into ancient pitfall:\n%s", slim)
	}
	if !strings.Contains(slim, "50 recent outcomes") {
		t.Fatalf("slim index missing bounded outcome count:\n%s", slim)
	}
}
